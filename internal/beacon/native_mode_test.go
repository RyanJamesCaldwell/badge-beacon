package beacon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeCopilotModeUsesOnlyPermissionMetadataAndTracksChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	t.Setenv("COPILOT_ALLOW_ALL", "")
	path := filepath.Join(home, "session-state", "fixture", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	initial := `{"type":"session.permissions_changed","data":{"allowAllPermissions":true,"allowAllPermissionMode":"on"}}` + "\n"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("copilot", "fixture", nil); mode != "unattended" {
		t.Fatalf("mode=%q", mode)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant.message","data":{"content":"unrelated transcript text"}}` + "\n" + `{"type":"session.permissions_changed","data":{"allowAllPermissions":false,"allowAllPermissionMode":"off"}}` + "\n")
	_ = f.Close()
	if mode := NativeMode("copilot", "fixture", nil); mode != "interactive" {
		t.Fatalf("cached mode failed to update: %q", mode)
	}
	if err := os.WriteFile(path, []byte(`{"type":"session.start","data":{}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("copilot", "fixture", nil); mode != ModeUnknown {
		t.Fatalf("missing mode was guessed: %q", mode)
	}
}

func TestNativeModeCannotReadOtherSessionsOrFollowOutsideTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("COPILOT_HOME", home)
	t.Setenv("COPILOT_ALLOW_ALL", "")
	if mode := NativeMode("copilot", "../../outside", nil); mode != "" {
		t.Fatal("unsafe ID accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outside, []byte(`{"type":"session_meta","payload":{"id":"fixture"}}`+"\n"+`{"type":"turn_context","payload":{"approval_policy":"never"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("codex", "fixture", []byte(`{"transcript_path":"`+outside+`"}`)); mode != "" {
		t.Fatal("read a transcript outside CLI home")
	}
	root := filepath.Join(home, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "rollout-fixture.jsonl")
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("codex", "fixture", nil); mode != "" {
		t.Fatal("followed transcript symlink outside CLI home")
	}
	_ = os.Remove(path)
	data := `{"type":"session_meta","payload":{"id":"someone-else"}}` + "\n" + `{"type":"turn_context","payload":{"approval_policy":"never"}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("codex", "fixture", nil); mode != ModeUnknown {
		t.Fatal("read mismatched session metadata")
	}
}

func TestNativeCodexModeBindsMetadataToSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	root := filepath.Join(home, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "rollout-fixture.jsonl")
	data := `{"type":"session_meta","payload":{"id":"fixture"}}` + "\n" + `{"type":"turn_context","payload":{"approval_policy":"never","sandbox_policy":{"type":"danger-full-access"}}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("codex", "fixture", nil); mode != "unattended" {
		t.Fatalf("mode=%q", mode)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"turn_context","payload":{"approval_policy":"on-request","sandbox_policy":{"type":"workspace-write"}}}` + "\n")
	_ = f.Close()
	if mode := NativeMode("codex", "fixture", nil); mode != "interactive" {
		t.Fatalf("mode change=%q", mode)
	}
}

func TestOversizedPermissionMetadataCannotRetainUnattendedMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	root := filepath.Join(home, "sessions", "2026", "12", "01")
	_ = os.MkdirAll(root, 0700)
	path := filepath.Join(root, "rollout-large.jsonl")
	data := `{"type":"session_meta","payload":{"id":"large"}}` + "\n" + `{"type":"turn_context","payload":{"approval_policy":"never"}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("codex", "large", nil); mode != ModeUnattended {
		t.Fatal(mode)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"turn_context","payload":{"large":"` + strings.Repeat("x", 70000) + `","approval_policy":"on-request"}}` + "\n")
	_ = f.Close()
	if mode := NativeMode("codex", "large", nil); mode != ModeUnknown {
		t.Fatalf("oversized metadata retained %q", mode)
	}
}

func TestNativeAutopilotModeChangesUseNewMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	t.Setenv("COPILOT_ALLOW_ALL", "")
	path := filepath.Join(home, "session-state", "pilot", "events.jsonl")
	_ = os.MkdirAll(filepath.Dir(path), 0700)
	if err := os.WriteFile(path, []byte(`{"type":"session.mode_changed","data":{"previousMode":"interactive","newMode":"autopilot"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode := NativeMode("copilot", "pilot", nil); mode != ModeUnattended {
		t.Fatal(mode)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"session.mode_changed","data":{"previousMode":"autopilot","newMode":"interactive"}}` + "\n")
	_ = f.Close()
	if mode := NativeMode("copilot", "pilot", nil); mode != ModeUnknown {
		t.Fatalf("unsupported permission evidence guessed %q", mode)
	}
}
