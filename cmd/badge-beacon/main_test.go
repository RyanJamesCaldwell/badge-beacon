package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ryanjamescaldwell/badge-beacon/internal/beacon"
)

func TestApprovalHookWaitsForDecision(t *testing.T) {
	tests := []struct {
		agent, event, input, decision string
	}{
		{"copilot", "permissionRequest", `{"sessionId":"s","toolName":"bash","toolArgs":"{\"command\":\"echo hi\"}"}`, "allow"},
		{"codex", "PermissionRequest", `{"session_id":"s","tool_name":"Bash","tool_input":{"command":"echo hi"}}`, "allow"},
		{"copilot", "permissionRequest", `{"sessionId":"s","toolName":"bash","toolArgs":"{\"command\":\"echo hi\"}"}`, "deny"},
		{"codex", "PermissionRequest", `{"session_id":"s","tool_name":"Bash","tool_input":{"command":"echo hi"}}`, "deny"},
	}
	for _, tt := range tests {
		t.Run(tt.agent+"/"+tt.decision, func(t *testing.T) {
			store := beacon.NewStore(3*time.Second, 0)
			server := httptest.NewServer((&beacon.Server{Store: store}).Handler())
			defer server.Close()
			reportHookBadge(t, server.URL)
			t.Setenv("BEACON_URL", server.URL)
			t.Setenv("BEACON_WAIT_SECONDS", "2")
			var output bytes.Buffer
			done := make(chan error, 1)
			go func() { done <- hook([]string{tt.agent, tt.event}, strings.NewReader(tt.input), &output) }()

			deadline := time.Now().Add(time.Second)
			var requestID string
			for time.Now().Before(deadline) {
				if snapshot := store.Snapshot(); snapshot.State == beacon.NeedsApproval {
					requestID = snapshot.RequestID
					break
				}
				time.Sleep(time.Millisecond)
			}
			if requestID == "" {
				t.Fatal("hook did not create an approval request")
			}
			select {
			case err := <-done:
				t.Fatalf("hook returned before a decision: %v", err)
			default:
			}
			if err := store.Resolve(requestID, tt.decision); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var actual, expected any
			if err := json.Unmarshal(output.Bytes(), &actual); err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(hookDecision(tt.agent, tt.event, tt.decision, "Denied on the badge"))
			_ = json.Unmarshal(want, &expected)
			if !bytes.Equal(bytes.TrimSpace(output.Bytes()), want) {
				t.Fatalf("hook output = %v; want %v", actual, expected)
			}
		})
	}
}

func TestHookPassesThroughWhenDaemonUnavailable(t *testing.T) {
	server := httptest.NewServer(nil)
	server.Close()
	t.Setenv("BEACON_URL", server.URL)
	tests := []struct {
		agent, event, input string
	}{
		{"copilot", "permissionRequest", `{"sessionId":"s","toolName":"bash"}`},
		{"codex", "PermissionRequest", `{"session_id":"s","tool_name":"Bash","tool_input":{"command":"echo hi"}}`},
		{"codex", "SessionStart", `{"session_id":"s"}`},
	}
	for _, tt := range tests {
		t.Run(tt.agent+"/"+tt.event, func(t *testing.T) {
			var output bytes.Buffer
			start := time.Now()
			if err := hook([]string{tt.agent, tt.event}, strings.NewReader(tt.input), &output); err != nil {
				t.Fatal(err)
			}
			if output.String() != "{}\n" {
				t.Fatalf("unavailable daemon returned %s", output.Bytes())
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("pass-through took %v", elapsed)
			}
		})
	}
}

func TestNotificationHookContactsDaemon(t *testing.T) {
	store := beacon.NewStore(3*time.Second, 0)
	server := httptest.NewServer((&beacon.Server{Store: store}).Handler())
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	var output bytes.Buffer
	if err := hook([]string{"codex", "SessionStart"}, strings.NewReader(`{"session_id":"plain-codex"}`), &output); err != nil {
		t.Fatal(err)
	}
	if snapshot := store.Snapshot(); snapshot.SessionID != "plain-codex" || snapshot.State != beacon.Working {
		t.Fatalf("daemon did not receive notification: %+v", snapshot)
	}
	if output.String() != "{}\n" {
		t.Fatalf("notification output = %s", output.Bytes())
	}
}

func TestApprovalHookPassesThroughWhenDaemonDisconnects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			writeHookHealth(w, true)
			return
		}
		if r.URL.Path == "/hook" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"test-request"}`))
			return
		}
		if r.URL.Path != "/wait-decision" || r.URL.Query().Get("id") != "test-request" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	var output bytes.Buffer
	err := hook([]string{"copilot", "permissionRequest"},
		strings.NewReader(`{"sessionId":"s","toolName":"bash"}`), &output)
	if err != nil {
		t.Fatal(err)
	}
	if output.String() != "{}\n" {
		t.Fatalf("disconnected daemon returned %s", output.Bytes())
	}
}

func TestCopilotStatusAndConfirmedUnattendedHooksDoNotCreateRequests(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	t.Setenv("COPILOT_ALLOW_ALL", "")
	path := filepath.Join(home, "session-state", "unattended", "events.jsonl")
	_ = os.MkdirAll(filepath.Dir(path), 0700)
	if err := os.WriteFile(path, []byte(`{"type":"session.permissions_changed","data":{"allowAllPermissions":true}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store := beacon.NewStore(time.Second, 0)
	server := httptest.NewServer((&beacon.Server{Store: store}).Handler())
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	for _, event := range []string{"preToolUse", "permissionRequest"} {
		var out bytes.Buffer
		if err := hook([]string{"copilot", event}, strings.NewReader(`{"sessionId":"unattended","toolName":"bash","toolInput":{"command":"echo fixture"}}`), &out); err != nil {
			t.Fatal(err)
		}
		if out.String() != "{}\n" {
			t.Fatal(out.String())
		}
		if store.Snapshot().State == beacon.NeedsApproval {
			t.Fatal("unattended/status hook manufactured an approval")
		}
	}
	if snapshot := store.Display(beacon.DisplayQuery{View: "sessions"}); snapshot.Catalog.Total != 0 {
		t.Fatal("confirmed unattended session is visible")
	}
}

func TestExpiredApprovalPassesThroughWithoutReturningDeny(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/health" {
			writeHookHealth(w, true)
		} else if r.URL.Path == "/hook" {
			_, _ = w.Write([]byte(`{"id":"fixture"}`))
		} else {
			_, _ = w.Write([]byte(`{"decision":"expired"}`))
		}
	}))
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	t.Setenv("COPILOT_ALLOW_ALL", "")
	t.Setenv("COPILOT_HOME", t.TempDir())
	var out bytes.Buffer
	if err := hook([]string{"copilot", "permissionRequest"}, strings.NewReader(`{"sessionId":"expire","toolName":"bash"}`), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{}\n" {
		t.Fatal("expiry claimed a native deny: " + out.String())
	}
}

func TestDemoObserverBindingUsesOnlyFirstNativeSessionStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binding.json")
	t.Setenv("BEACON_DEMO_SESSION_FILE", path)
	recordDemoSession(beacon.HookEvent{Agent: "copilot", Event: "preToolUse", SessionID: "wrong"})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("bound before SessionStart")
	}
	recordDemoSession(beacon.HookEvent{Agent: "copilot", Event: "sessionStart", SessionID: "demo"})
	recordDemoSession(beacon.HookEvent{Agent: "copilot", Event: "sessionStart", SessionID: "other"})
	data, _ := os.ReadFile(path)
	if !bytes.Contains(data, []byte(`"session_id":"demo"`)) || !bytes.Contains(data, []byte(beacon.SessionKey("copilot", "demo"))) {
		t.Fatal(string(data))
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal("demo binding is not private")
	}
}

func TestConcurrentIdenticalCodexRequestsRequireSeparateDecisions(t *testing.T) {
	store := beacon.NewStore(time.Minute, 0)
	api := (&beacon.Server{Store: store}).Handler()
	ids := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hook" {
			api.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		var result struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &result)
		ids <- result.ID
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	defer server.Close()
	reportHookBadge(t, server.URL)
	t.Setenv("BEACON_URL", server.URL)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("BEACON_WAIT_SECONDS", "3")
	type finished struct {
		output string
		err    error
	}
	done := make(chan finished, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var output bytes.Buffer
			err := hook([]string{"codex", "PermissionRequest"}, strings.NewReader(`{"session_id":"identical-session","tool_name":"Bash","tool_input":{"command":"echo fixture"}}`), &output)
			done <- finished{output.String(), err}
		}()
	}
	readID := func() string {
		select {
		case id := <-ids:
			return id
		case <-time.After(time.Second):
			t.Fatal("second request did not receive its own daemon ID")
			return ""
		}
	}
	first, second := readID(), readID()
	if first == "" || second == "" || first == second {
		t.Fatal("requests did not receive distinct IDs")
	}
	if err := store.Resolve(first, "allow"); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || !strings.Contains(result.output, `"behavior":"allow"`) {
			t.Fatal(result)
		}
	case <-time.After(time.Second):
		t.Fatal("first request did not complete")
	}
	select {
	case result := <-done:
		t.Fatalf("second request reused first decision: %+v", result)
	case <-time.After(30 * time.Millisecond):
	}
	if snapshot := store.Snapshot(); snapshot.State != beacon.NeedsApproval || snapshot.RequestID != second {
		t.Fatalf("second request is not pending: %+v", snapshot)
	}
	if err := store.Resolve(second, "deny"); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || !strings.Contains(result.output, `"behavior":"deny"`) {
			t.Fatal(result)
		}
	case <-time.After(time.Second):
		t.Fatal("second request did not complete")
	}
}

func TestTerminalProgressAndSessionEndUnblockPendingHook(t *testing.T) {
	cases := []struct {
		name, agent, reqEvent, reqInput, followEvent, followInput string
		wantState                                                 beacon.Status
	}{
		{
			"copilot terminal approves first", "copilot",
			"permissionRequest", `{"sessionId":"s-term","toolName":"bash","toolArgs":"{\"command\":\"echo hi\"}"}`,
			"postToolUse", `{"sessionId":"s-term","toolName":"bash"}`,
			beacon.Working,
		},
		{
			"codex terminal approves first", "codex",
			"PermissionRequest", `{"session_id":"s-term","tool_name":"Bash","tool_input":{"command":"echo hi"}}`,
			"PostToolUse", `{"session_id":"s-term","tool_name":"Bash"}`,
			beacon.Working,
		},
		{
			"copilot session ends while pending", "copilot",
			"permissionRequest", `{"sessionId":"s-end","toolName":"bash"}`,
			"sessionEnd", `{"sessionId":"s-end"}`,
			beacon.Done,
		},
		{
			"codex session ends while pending", "codex",
			"PermissionRequest", `{"session_id":"s-end","tool_name":"Bash"}`,
			"SessionEnd", `{"session_id":"s-end"}`,
			beacon.Done,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			store := beacon.NewStore(5*time.Second, 0)
			server := httptest.NewServer((&beacon.Server{Store: store}).Handler())
			defer server.Close()
			reportHookBadge(t, server.URL)
			t.Setenv("BEACON_URL", server.URL)
			t.Setenv("BEACON_WAIT_SECONDS", "5")
			var output bytes.Buffer
			done := make(chan error, 1)
			go func() { done <- hook([]string{tt.agent, tt.reqEvent}, strings.NewReader(tt.reqInput), &output) }()

			deadline := time.Now().Add(time.Second)
			for store.Snapshot().State != beacon.NeedsApproval && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if store.Snapshot().State != beacon.NeedsApproval {
				t.Fatal("hook did not enter needs-approval")
			}

			var followOut bytes.Buffer
			if err := hook([]string{tt.agent, tt.followEvent}, strings.NewReader(tt.followInput), &followOut); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil || output.String() != "{}\n" {
					t.Fatalf("pending hook did not pass through cleanly: %q %v", output.String(), err)
				}
			case <-time.After(time.Second):
				t.Fatal("pending hook stayed blocked after session moved on")
			}
			if got := store.Snapshot().State; got != tt.wantState {
				t.Fatalf("badge state = %s; want %s", got, tt.wantState)
			}
		})
	}
}
