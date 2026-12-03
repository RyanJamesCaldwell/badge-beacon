package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
)

var events = map[string][]string{
	"codex":   {"SessionStart", "UserPromptSubmit", "PreToolUse", "PermissionRequest", "PostToolUse", "Stop", "SessionEnd"},
	"copilot": {"sessionStart", "userPromptSubmitted", "preToolUse", "permissionRequest", "postToolUse", "postToolUseFailure", "agentStop", "sessionEnd"},
}

func declaration(agent, event, command string) json.RawMessage {
	h := map[string]any{"type": "command"}
	timeout := 5
	if event == "PermissionRequest" || event == "permissionRequest" {
		timeout = 300
	}
	if agent == "codex" {
		h["command"], h["timeout"] = command, timeout
		if event == "SessionEnd" {
			h["timeout"] = 3
		}
		if event == "PermissionRequest" {
			h["statusMessage"] = "Waiting for badge approval"
		}
	} else {
		h["bash"], h["timeoutSec"] = command, timeout
	}
	b, _ := json.Marshal(h)
	return b
}

func declarations(binary, agent string) map[string]json.RawMessage {
	result := map[string]json.RawMessage{}
	for _, event := range events[agent] {
		result[event] = declaration(agent, event, shellQuote(binary)+" hook "+agent+" "+event)
	}
	return result
}

func equalJSON(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func hookCommand(raw json.RawMessage, agent string) string {
	var h map[string]json.RawMessage
	_ = json.Unmarshal(raw, &h)
	field := "command"
	if agent == "copilot" {
		field = "bash"
	}
	var command string
	_ = json.Unmarshal(h[field], &command)
	return command
}

func modifiedHook(h, old, desired json.RawMessage, agent string) bool {
	command := hookCommand(h, agent)
	if command == "" {
		return false
	}
	known := []json.RawMessage{old, desired}
	for _, raw := range known {
		c := hookCommand(raw, agent)
		if c != "" && (command == c || strings.HasPrefix(command, c+" ")) {
			return true
		}
	}
	return false
}

// mergeHooks retains Codex group indices and replaces handlers in place. On
// removal, a mixed group is refused if deleting our handler would reindex an
// unrelated handler. There is no safe synthetic placeholder command to insert.
func mergeHooks(data []byte, agent string, old, desired map[string]json.RawMessage) ([]byte, error) {
	touched := len(desired) > 0
	doc := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, err
		}
		if doc == nil {
			return nil, errors.New("hook document must be an object")
		}
	}
	hooks := map[string]json.RawMessage{}
	if raw, ok := doc["hooks"]; ok {
		if err := json.Unmarshal(raw, &hooks); err != nil || hooks == nil {
			return nil, errors.New("hooks must be an object")
		}
	}
	for _, event := range events[agent] {
		var entries []json.RawMessage
		if raw, ok := hooks[event]; ok {
			if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
				return nil, fmt.Errorf("%s hook list must be an array", event)
			}
		}
		found := false
		var output []json.RawMessage
		for _, entry := range entries {
			if agent == "copilot" {
				if equalJSON(entry, old[event]) || equalJSON(entry, desired[event]) {
					touched = true
					if h, ok := desired[event]; ok && !found {
						output = append(output, h)
						found = true
					}
				} else {
					if modifiedHook(entry, old[event], desired[event], agent) {
						return nil, fmt.Errorf("%s contains an edited Badge Beacon hook; preserve your edit before rerunning setup/uninstall", event)
					}
					output = append(output, entry)
				}
				continue
			}
			group := map[string]json.RawMessage{}
			if err := json.Unmarshal(entry, &group); err != nil || group == nil {
				return nil, fmt.Errorf("%s group must be an object", event)
			}
			var handlers []json.RawMessage
			if err := json.Unmarshal(group["hooks"], &handlers); err != nil || handlers == nil {
				return nil, fmt.Errorf("%s group hooks must be an array", event)
			}
			var kept []json.RawMessage
			for i, handler := range handlers {
				if equalJSON(handler, old[event]) || equalJSON(handler, desired[event]) {
					touched = true
					if h, ok := desired[event]; ok && !found {
						kept = append(kept, h)
						found = true
						continue
					}
					for _, later := range handlers[i+1:] {
						if !equalJSON(later, old[event]) {
							return nil, fmt.Errorf("%s has a mixed hook group; move the Badge Beacon handler after unrelated handlers before removal", event)
						}
					}
				} else {
					if modifiedHook(handler, old[event], desired[event], agent) {
						return nil, fmt.Errorf("%s contains an edited Badge Beacon hook; preserve your edit before rerunning setup/uninstall", event)
					}
					kept = append(kept, handler)
				}
			}
			if kept == nil {
				kept = []json.RawMessage{}
			}
			group["hooks"], _ = json.Marshal(kept)
			raw, _ := json.Marshal(group)
			output = append(output, raw)
		}
		if h, ok := desired[event]; ok && !found {
			if agent == "codex" {
				h, _ = json.Marshal(map[string]any{"hooks": []json.RawMessage{h}})
			}
			output = append(output, h)
		}
		if output == nil {
			output = []json.RawMessage{}
		}
		if len(entries) > 0 || len(output) > 0 {
			hooks[event], _ = json.Marshal(output)
		}
	}
	if !touched {
		return data, nil
	}
	doc["hooks"], _ = json.Marshal(hooks)
	if agent == "copilot" {
		if _, ok := doc["version"]; !ok {
			doc["version"] = json.RawMessage(`1`)
		}
	}
	result, err := json.MarshalIndent(doc, "", "  ")
	return append(result, '\n'), err
}

type hookChange struct {
	before savedFile
	after  []byte
}

func (m *manager) currentHookPath(agent string) string {
	if agent == "copilot" {
		return m.p.copilot
	}
	return m.p.codex
}

func (m *manager) hookPath(s settings, agent string) string {
	if path := s.HookPaths[agent]; path != "" {
		return path
	}
	return m.currentHookPath(agent)
}

func (m *manager) hookPlan(previous, next settings) ([]hookChange, error) {
	var changes []hookChange
	for _, agent := range []string{"codex", "copilot"} {
		if len(previous.Hooks[agent]) == 0 && len(next.Hooks[agent]) == 0 {
			continue
		}
		oldPath, newPath := m.hookPath(previous, agent), m.hookPath(next, agent)
		paths := []string{oldPath}
		if newPath != oldPath {
			paths = append(paths, newPath)
		}
		for _, path := range paths {
			var old, desired map[string]json.RawMessage
			if path == oldPath {
				old = previous.Hooks[agent]
			}
			if path == newPath {
				desired = next.Hooks[agent]
			}
			if len(old) == 0 && len(desired) == 0 {
				continue
			}
			before, err := snapshot(path)
			if err != nil {
				return nil, err
			}
			if !before.exists && len(desired) == 0 {
				continue
			}
			after, err := mergeHooks(before.data, agent, old, desired)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			if !equalJSON(before.data, after) {
				changes = append(changes, hookChange{before, after})
			}
		}
	}
	return changes, nil
}

func (m *manager) applyHooks(changes []hookChange) error {
	for _, change := range changes {
		// Recheck after staging so concurrent editors are not overwritten.
		current, err := os.ReadFile(change.before.path)
		if change.before.exists {
			if err != nil || string(current) != string(change.before.data) {
				return fmt.Errorf("hook file changed during setup: %s", change.before.path)
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("hook file appeared during setup: %s", change.before.path)
		}
		if err := m.backup(change.before); err != nil {
			return err
		}
		if err := atomicWrite(change.before.path, change.after, 0600); err != nil {
			return err
		}
	}
	return nil
}
