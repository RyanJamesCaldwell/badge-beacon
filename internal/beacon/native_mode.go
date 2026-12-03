package beacon

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// NativeMode reads only permission metadata for the session that invoked the
// hook. No transcript text or tool arguments leave this adapter. Copilot 1.0.117
// omits mode from hook inputs and invokes permissionRequest before native policy.
func NativeMode(agent, sessionID string, payload []byte) string {
	if !safeSessionID(sessionID) {
		return ""
	}
	path := nativeModePath(agent, sessionID, payload)
	if path != "" {
		if mode := readNativeMode(agent, sessionID, path); mode != "" {
			return mode
		}
	}
	if agent == "copilot" {
		switch strings.ToLower(strings.TrimSpace(os.Getenv("COPILOT_ALLOW_ALL"))) {
		case "true", "1", "yes", "on", "y":
			return "unattended"
		}
	}
	return ""
}

func safeSessionID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func cliHome(agent string) string {
	key := "CODEX_HOME"
	name := ".codex"
	if agent == "copilot" {
		key = "COPILOT_HOME"
		name = ".copilot"
	}
	if root := os.Getenv(key); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, name)
}

func containedFile(root, path string) string {
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(base, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return real
}

func nativeModePath(agent, id string, payload []byte) string {
	home := cliHome(agent)
	if agent == "copilot" {
		root := filepath.Join(home, "session-state")
		path := containedFile(root, filepath.Join(root, id, "events.jsonl"))
		base, err := filepath.EvalSymlinks(root)
		if err != nil || path != filepath.Join(base, id, "events.jsonl") {
			return ""
		}
		return path
	}
	if agent != "codex" {
		return ""
	}
	var hook struct {
		Transcript string `json:"transcript_path"`
	}
	_ = json.Unmarshal(payload, &hook)
	for _, dir := range []string{"sessions", "archived_sessions"} {
		root := filepath.Join(home, dir)
		if hook.Transcript != "" {
			if path := containedFile(root, hook.Transcript); path != "" {
				return path
			}
		}
		// Only names for this exact registered session are inspected. There is
		// no process scan and no enumeration of other sessions' transcript text.
		pattern := filepath.Join(root, "*", "*", "*", "*"+id+".jsonl")
		if dir == "archived_sessions" {
			pattern = filepath.Join(root, "*"+id+".jsonl")
		}
		matches, _ := filepath.Glob(pattern)
		if len(matches) == 1 {
			return containedFile(root, matches[0])
		}
	}
	return ""
}

type nativeEvidence struct {
	Offset     int64  `json:"offset"`
	Inode      uint64 `json:"inode"`
	Permission string `json:"permission,omitempty"`
	AgentMode  string `json:"agent_mode,omitempty"`
	Bound      bool   `json:"bound"`
}

func readNativeMode(agent, id, path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	dir := filepath.Join(os.TempDir(), "badge-beacon-modes-"+strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ""
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(agent + "\n" + id + "\n" + path))
	key := filepath.Join(dir, hex.EncodeToString(sum[:]))
	lock, err := os.OpenFile(key+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return ""
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return ""
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	var evidence nativeEvidence
	if raw, err := os.ReadFile(key + ".json"); err == nil {
		_ = json.Unmarshal(raw, &evidence)
	}
	if evidence.Inode != stat.Ino || evidence.Offset > info.Size() {
		evidence = nativeEvidence{Inode: stat.Ino}
	}
	if _, err := f.Seek(evidence.Offset, io.SeekStart); err != nil {
		return ""
	}
	r := bufio.NewReaderSize(io.LimitReader(f, 32*1024*1024), 64*1024)
	cursor := evidence.Offset
	skipping := false
	for {
		line, readErr := r.ReadSlice('\n')
		cursor += int64(len(line))
		if readErr == bufio.ErrBufferFull {
			if !skipping {
				kind := nativeRecordType(line)
				switch kind {
				case "", "turn_context", "session_meta", "session.permissions_changed", "permission.requested", "session.mode_changed", "assistant.turn_start":
					evidence.Permission = ModeUnknown
					evidence.AgentMode = ""
					if kind == "session_meta" || kind == "" {
						evidence.Bound = false
					}
				}
			}
			skipping = true
			continue
		}
		if readErr != nil {
			break
		} // An incomplete final record is retried later.
		if !skipping {
			foldNativeEvidence(&evidence, agent, id, line)
		}
		skipping = false
		evidence.Offset = cursor
	}
	data, _ := json.Marshal(evidence)
	if tmp, err := os.CreateTemp(dir, ".mode-"); err == nil {
		name := tmp.Name()
		_ = tmp.Chmod(0600)
		_, _ = tmp.Write(data)
		_ = tmp.Close()
		_ = os.Rename(name, key+".json")
		_ = os.Remove(name)
	}
	if evidence.Offset < info.Size() {
		return ModeUnknown
	}
	if agent == "codex" && !evidence.Bound {
		return ModeUnknown
	}
	if evidence.AgentMode == "autopilot" || evidence.Permission == "unattended" {
		return "unattended"
	}
	if evidence.Permission == "" {
		return ModeUnknown
	}
	return evidence.Permission
}

func nativeRecordType(prefix []byte) string {
	d := json.NewDecoder(bytes.NewReader(prefix))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return ""
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return ""
		}
		if key == "type" {
			var kind string
			_ = d.Decode(&kind)
			return kind
		}
		var discard json.RawMessage
		if d.Decode(&discard) != nil {
			return ""
		}
	}
	return ""
}

func foldNativeEvidence(e *nativeEvidence, agent, id string, line []byte) {
	var event struct {
		Type    string                     `json:"type"`
		Data    map[string]json.RawMessage `json:"data"`
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if agent == "copilot" {
		d := event.Data
		if event.Type == "session.permissions_changed" {
			var all bool
			if raw, ok := d["allowAllPermissions"]; ok && json.Unmarshal(raw, &all) == nil {
				if all {
					e.Permission = "unattended"
				} else {
					e.Permission = "interactive"
				}
			}
		} else if event.Type == "permission.requested" {
			var mode string
			_ = json.Unmarshal(d["permissionMode"], &mode)
			if mode == "manual" || mode == "assisted" {
				e.Permission = "interactive"
			} else if mode == "allow-all" {
				e.Permission = "unattended"
			}
			_ = json.Unmarshal(d["agentMode"], &e.AgentMode)
		} else if event.Type == "session.mode_changed" || event.Type == "assistant.turn_start" {
			var mode string
			field := "newMode"
			if event.Type == "assistant.turn_start" {
				field = "agentMode"
			}
			_ = json.Unmarshal(d[field], &mode)
			if mode == "interactive" || mode == "plan" || mode == "autopilot" {
				e.AgentMode = mode
			}
		}
		return
	}
	if event.Type == "session_meta" {
		var actual string
		_ = json.Unmarshal(event.Payload["id"], &actual)
		e.Bound = actual == id
	}
	if event.Type != "turn_context" || !e.Bound {
		return
	}
	var policy string
	_ = json.Unmarshal(event.Payload["approval_policy"], &policy)
	var sandbox struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(event.Payload["sandbox_policy"], &sandbox)
	if policy == "never" || sandbox.Type == "danger-full-access" {
		e.Permission = "unattended"
	} else if policy != "" {
		e.Permission = "interactive"
	}
}
