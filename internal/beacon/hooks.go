package beacon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// ParseHook accepts the native Copilot and Codex hook payload formats.
func ParseHook(agent, event string, data []byte) (HookEvent, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		return HookEvent{}, fmt.Errorf("invalid hook JSON: %w", err)
	}
	if payload == nil {
		return HookEvent{}, errors.New("hook payload must be an object")
	}
	e := HookEvent{
		Agent:     agent,
		Event:     event,
		SessionID: stringField(payload, "sessionId", "session_id"),
		Tool:      cleanSummary(stringField(payload, "toolName", "tool_name"), 24),
		Project:   projectName(stringField(payload, "cwd", "working_directory", "workingDirectory")),
		Mode:      permissionMode(stringField(payload, "permission_mode", "permissionMode")),
	}
	if !validSessionID(e.SessionID) {
		return HookEvent{}, errors.New("hook payload is missing a valid session id")
	}
	for _, key := range []string{"toolArgs", "tool_input", "toolInput"} {
		if value, ok := payload[key]; ok {
			e.Summary, e.Truncated = summarizeArgs(value)
			break
		}
	}
	e.Failed = event == "postToolUseFailure" || event == "errorOccurred"
	for _, key := range []string{"toolResult", "tool_result"} {
		if raw := payload[key]; len(raw) != 0 {
			var result map[string]json.RawMessage
			if json.Unmarshal(raw, &result) == nil {
				kind := stringField(result, "resultType", "result_type")
				e.Failed = e.Failed || kind == "failure" || kind == "error"
			}
		}
	}
	return e, nil
}

func stringField(fields map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var value string
		if json.Unmarshal(fields[key], &value) == nil && value != "" {
			return value
		}
	}
	return ""
}

func summarizeArgs(raw json.RawMessage) (string, bool) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&value) != nil {
		return "", false
	}
	if encoded, ok := value.(string); ok {
		var nested any
		if json.Unmarshal([]byte(encoded), &nested) == nil {
			value = nested
		} else {
			return displaySummary(encoded)
		}
	}
	if fields, ok := value.(map[string]any); ok {
		for _, key := range []string{"command", "cmd", "description", "file_path", "path", "query", "pattern"} {
			if text, ok := fields[key].(string); ok && text != "" {
				return displaySummary(text)
			}
		}
	}
	return "", false
}

func cleanSummary(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if limit >= 3 && len(runes) > limit {
		return string(runes[:limit-3]) + "..."
	}
	return value
}

func displaySummary(value string) (string, bool) {
	full := cleanSummary(value, -1)
	summary := cleanSummary(full, 96)
	return summary, summary != full
}

// Only explicit permission evidence is interpreted here. Agent mode such as
// autopilot does not establish whether tool permissions have been bypassed.
func permissionMode(value string) string {
	switch strings.ToLower(value) {
	case "bypasspermissions", "bypass-permissions", "full-access", "fullaccess", "allow-all", "allowall", "never", "auto-approve", "autoapprove":
		return ModeUnattended
	case "default", "manual", "interactive", "on-request", "ask", "acceptedits", "accept-edits":
		return ModeInteractive
	case "unknown":
		return ModeUnknown
	}
	return ""
}

func HookDecision(agent, decision, reason string) any {
	if agent == "copilot" {
		out := map[string]any{"permissionDecision": decision}
		if decision == "deny" {
			out["permissionDecisionReason"] = reason
		}
		return out
	}
	result := map[string]any{"behavior": decision}
	if decision == "deny" {
		result["message"] = reason
	}
	return map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName": "PermissionRequest",
			"decision":      result,
		},
	}
}
