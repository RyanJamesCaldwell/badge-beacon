package install

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func document(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCodexUpdatePreservesUnrelatedTrustIdentities(t *testing.T) {
	old := declarations("/tmp/installed old beacon", "codex")
	unrelated := json.RawMessage(`{"type":"command","command":"rex hook","timeout":5}`)
	later := json.RawMessage(`{"type":"command","command":"friction hook","timeout":5}`)
	input, _ := json.Marshal(map[string]any{"description": "keep this", "extra": map[string]any{"x": true}, "hooks": map[string]any{
		"SessionStart":     []any{map[string]any{"hooks": []json.RawMessage{unrelated}}, map[string]any{"hooks": []json.RawMessage{old["SessionStart"]}}, map[string]any{"matcher": "*", "hooks": []json.RawMessage{later}}},
		"PostModelRequest": []any{map[string]any{"hooks": []json.RawMessage{unrelated}}},
	}})
	desired := declarations("/tmp/installed ' beacon", "codex")
	out, err := mergeHooks(input, "codex", old, desired)
	if err != nil {
		t.Fatal(err)
	}
	before, after := document(t, input), document(t, out)
	if !equalJSON(mustJSON(before["extra"]), mustJSON(after["extra"])) || before["description"] != after["description"] {
		t.Fatal("top-level metadata changed")
	}
	bHooks, aHooks := before["hooks"].(map[string]any), after["hooks"].(map[string]any)
	bGroups, aGroups := bHooks["SessionStart"].([]any), aHooks["SessionStart"].([]any)
	for _, i := range []int{0, 2} {
		if !equalJSON(mustJSON(bGroups[i]), mustJSON(aGroups[i])) {
			t.Fatalf("unrelated group %d changed", i)
		}
	}
	if !equalJSON(mustJSON(bHooks["PostModelRequest"]), mustJSON(aHooks["PostModelRequest"])) {
		t.Fatal("unrelated event changed")
	}
	again, err := mergeHooks(out, "codex", desired, desired)
	if err != nil || string(again) != string(out) {
		t.Fatalf("not idempotent: %v", err)
	}
	removed, err := mergeHooks(out, "codex", desired, nil)
	if err != nil {
		t.Fatal(err)
	}
	groups := document(t, removed)["hooks"].(map[string]any)["SessionStart"].([]any)
	if len(groups) != 3 || len(groups[1].(map[string]any)["hooks"].([]any)) != 0 {
		t.Fatal("uninstall reindexed groups")
	}
	if !equalJSON(mustJSON(bGroups[2]), mustJSON(groups[2])) {
		t.Fatal("uninstall changed later unrelated group")
	}
}

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func TestHookEditsAndMalformedDocumentsAreNotOverwritten(t *testing.T) {
	desired := declarations("/tmp/beacon", "codex")
	for _, input := range []string{`null`, `[]`, `{"hooks":null}`, `{"hooks":{"SessionStart":{}}}`, `{"hooks":{"SessionStart":[{"hooks":null}]}}`} {
		if _, err := mergeHooks([]byte(input), "codex", nil, desired); err == nil {
			t.Errorf("accepted malformed hooks: %s", input)
		}
	}
	var edited map[string]any
	_ = json.Unmarshal(desired["SessionStart"], &edited)
	edited["timeout"] = 42
	input := mustJSON(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{edited}}}}})
	if _, err := mergeHooks(input, "codex", desired, desired); err == nil {
		t.Fatal("silently replaced edited hook")
	}
	if _, err := mergeHooks(input, "codex", desired, nil); err == nil {
		t.Fatal("uninstall accepted edited hook")
	}
}

func TestMixedCodexGroupUpdateAndSafeRemoval(t *testing.T) {
	desired := declarations("/tmp/new", "codex")
	old := declarations("/tmp/old", "codex")
	other := json.RawMessage(`{"type":"command","command":"unrelated","timeout":5}`)
	input := mustJSON(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{"matcher": "*", "hooks": []json.RawMessage{old["SessionStart"], other}}}}})
	out, err := mergeHooks(input, "codex", old, desired)
	if err != nil {
		t.Fatal(err)
	}
	group := document(t, out)["hooks"].(map[string]any)["SessionStart"].([]any)[0].(map[string]any)
	if group["matcher"] != "*" || !equalJSON(mustJSON(group["hooks"].([]any)[1]), other) {
		t.Fatal("mixed group metadata/index changed")
	}
	if _, err := mergeHooks(out, "codex", desired, nil); err == nil {
		t.Fatal("removal would reindex unrelated handler")
	}
}

func TestCopilotInstallAndUninstallPreserveOtherHooks(t *testing.T) {
	input := []byte(`{"version":1,"extra":"retain","hooks":{"preToolUse":[{"type":"command","bash":"other","timeoutSec":9}]}}`)
	desired := declarations("/tmp/beacon", "copilot")
	out, err := mergeHooks(input, "copilot", nil, desired)
	if err != nil {
		t.Fatal(err)
	}
	again, err := mergeHooks(out, "copilot", desired, desired)
	if err != nil || string(out) != string(again) {
		t.Fatal("Copilot setup duplicates handlers")
	}
	removed, err := mergeHooks(out, "copilot", desired, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := document(t, removed)
	list := d["hooks"].(map[string]any)["preToolUse"].([]any)
	if d["extra"] != "retain" || len(list) != 1 || list[0].(map[string]any)["bash"] != "other" {
		t.Fatal("unrelated Copilot config changed")
	}
}

func TestShellQuotingRoundTrip(t *testing.T) {
	value := "/tmp/it isn't $(touch SHOULD_NOT_EXIST) `echo bad`\nbeacon"
	output, err := exec.Command("/bin/sh", "-c", "printf '%s' "+shellQuote(value)).Output()
	if err != nil || string(output) != value {
		t.Fatalf("unsafe quoting: %q %v", output, err)
	}
}

func TestHookPlanDetectsConcurrentEditsAndBacksUp(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	m := manager{p: userPaths(t.TempDir())}
	initial := []byte(`{"hooks":{"PostModelRequest":[]},"note":"preserve"}`)
	if err := atomicWrite(m.p.codex, initial, 0600); err != nil {
		t.Fatal(err)
	}
	previous := settings{Hooks: map[string]map[string]json.RawMessage{}}
	next := settings{Hooks: map[string]map[string]json.RawMessage{"codex": declarations(m.p.binary, "codex")}}
	changes, err := m.hookPlan(previous, next)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(m.p.codex, []byte(`{"hooks":{},"new":"user edit"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.applyHooks(changes); err == nil {
		t.Fatal("concurrent edit overwritten")
	}
	if err := atomicWrite(m.p.codex, initial, 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.applyHooks(changes); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(m.p.data, "backups", "*", "hooks.json"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("missing backup: %v", err)
	}
	data, _ := os.ReadFile(backups[0])
	if string(data) != string(initial) {
		t.Fatal("backup does not contain original")
	}
	info, _ := os.Stat(backups[0])
	if info.Mode().Perm() != 0600 {
		t.Fatal("backup is not private")
	}
	if strings.Contains(string(data), "badge-beacon") {
		t.Fatal("backup captured new config instead")
	}
}
