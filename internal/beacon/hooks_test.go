package beacon

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseRealHookPayloads(t *testing.T) {
	cases := []struct {
		name, agent, event, input, session, tool, summary string
	}{
		{"copilot", "copilot", "preToolUse",
			`{"sessionId":"abc","toolName":"bash","toolArgs":"{\"command\":\"git status\\n--short\"}"}`,
			"abc", "bash", "git status --short"},
		{"codex", "codex", "PermissionRequest",
			`{"session_id":"xyz","tool_name":"Bash","tool_input":{"command":"echo safe","description":"reason"}}`,
			"xyz", "Bash", "echo safe"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			e, err := ParseHook(tt.agent, tt.event, []byte(tt.input))
			if err != nil {
				t.Fatal(err)
			}
			if e.SessionID != tt.session || e.Tool != tt.tool || e.Summary != tt.summary {
				t.Fatalf("parsed %+v", e)
			}
		})
	}
	if _, err := ParseHook("copilot", "sessionStart", []byte(`{}`)); err == nil {
		t.Fatal("missing session id accepted")
	}
}

func TestHookDecisionWireFormats(t *testing.T) {
	copilot, _ := json.Marshal(HookDecision("copilot", "deny", "no"))
	if string(copilot) != `{"permissionDecision":"deny","permissionDecisionReason":"no"}` {
		t.Fatalf("Copilot decision = %s", copilot)
	}
	codex, _ := json.Marshal(HookDecision("codex", "allow", ""))
	if string(codex) != `{"hookSpecificOutput":{"decision":{"behavior":"allow"},"hookEventName":"PermissionRequest"}}` {
		t.Fatalf("Codex decision = %s", codex)
	}
}

func TestHookContextPermissionEvidenceAndNativeCopilotArgs(t *testing.T) {
	cases := []struct{ payload, project, mode, summary string }{
		{`{"sessionId":"native","cwd":"/workspace/code/demo","permissionMode":"manual","toolName":"bash","toolInput":{"command":"echo hello"}}`, "demo", ModeInteractive, "echo hello"},
		{`{"session_id":"native","cwd":"C:\\private\\repo","permission_mode":"bypassPermissions"}`, "repo", ModeUnattended, ""},
		{`{"sessionId":"native","agentMode":"autopilot"}`, "", "", ""},
		{`{"sessionId":"native","permissionMode":"new-unknown-mode"}`, "", "", ""},
	}
	for _, tt := range cases {
		e, err := ParseHook("copilot", "permissionRequest", []byte(tt.payload))
		if err != nil || e.Project != tt.project || e.Mode != tt.mode || e.Summary != tt.summary {
			t.Fatalf("context: %+v %v", e, err)
		}
	}
}

func TestHookSummaryMarksTruncationAndRemovesControlFormatting(t *testing.T) {
	input := map[string]any{"session_id": "safe", "tool_name": "Bash", "cwd": "/secret/repo", "tool_input": map[string]string{"command": "echo \u202ehidden\u001b " + strings.Repeat("x", 150)}}
	raw, _ := json.Marshal(input)
	e, err := ParseHook("codex", "PermissionRequest", raw)
	if err != nil || !e.Truncated || len([]rune(e.Summary)) > 96 || strings.ContainsAny(e.Summary, "\u202e\u001b") {
		t.Fatalf("unsafe or unmarked preview: %+v %v", e, err)
	}
}
