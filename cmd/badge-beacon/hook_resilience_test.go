package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ryanjamescaldwell/badge-beacon/internal/beacon"
)

func reportHookBadge(t *testing.T, base string) {
	t.Helper()
	response, err := http.Post(base+"/seen", "application/json", strings.NewReader(`{"state":"idle"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("could not report fixture badge presence")
	}
}

func writeHookHealth(w http.ResponseWriter, present bool) {
	seen := time.Time{}
	if present {
		seen = time.Now()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"product": "badge-beacon", "badge": map[string]any{
		"transport": "wifi", "seen_at": seen,
	}})
}

func requireHookPassThrough(t *testing.T, input io.Reader) {
	t.Helper()
	var output bytes.Buffer
	if err := hook([]string{"codex", "PermissionRequest"}, input, &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != "{}\n" {
		t.Fatalf("failure changed native policy: %s", output.String())
	}
}

type unreadableHookInput struct{}

func (unreadableHookInput) Read([]byte) (int, error) { return 0, errors.New("private input error") }

func TestHookFailureProcess(t *testing.T) {
	if os.Getenv("BEACON_TEST_HOOK_PROCESS") == "1" {
		agent, event := "codex", "PermissionRequest"
		if os.Getenv("BEACON_TEST_HOOK_AGENT") == "copilot" {
			agent, event = "copilot", "permissionRequest"
		}
		os.Args = []string{"badge-beacon", "hook", agent, event}
		main()
		os.Exit(0)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private service failure", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for _, agent := range []string{"codex", "copilot"} {
		for _, input := range []string{`{"session_id":"offline"}`, `invalid JSON`} {
			command := exec.Command(os.Args[0], "-test.run=^TestHookFailureProcess$")
			command.Env = append(os.Environ(), "BEACON_TEST_HOOK_PROCESS=1", "BEACON_TEST_HOOK_AGENT="+agent,
				"BEACON_URL="+server.URL, "BEACON_DEBUG=")
			command.Stdin = strings.NewReader(input)
			var stderr bytes.Buffer
			command.Stderr = &stderr
			stdout, err := command.Output()
			if err != nil || string(stdout) != "{}\n" || stderr.Len() != 0 {
				t.Fatalf("%s hook failure was not quiet pass-through: stdout=%q stderr=%q error=%v", agent, stdout, stderr.String(), err)
			}
		}
	}
}

func TestMalformedHookInputDoesNotDenyOrContactBridge(t *testing.T) {
	var contacts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	t.Setenv("BEACON_DEBUG", "")
	var diagnostics bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&diagnostics)
	defer log.SetOutput(previous)
	for _, input := range []io.Reader{
		unreadableHookInput{}, strings.NewReader(`not JSON`), strings.NewReader(`{}`),
		strings.NewReader(`{"session_id":"s"}` + strings.Repeat(" ", 1024*1024)),
	} {
		requireHookPassThrough(t, input)
	}
	if contacts.Load() != 0 || diagnostics.Len() != 0 {
		t.Fatal("invalid input contacted bridge or emitted hook warnings")
	}
}

func TestApprovalWithoutFreshBadgeDoesNotCreateGate(t *testing.T) {
	for _, fixture := range []struct {
		name, product, transport string
		age                      time.Duration
	}{
		{"no badge", "badge-beacon", "wifi", 100 * 365 * 24 * time.Hour},
		{"stale badge", "badge-beacon", "wifi", hookPresenceMaxAge + time.Second},
		{"future timestamp", "badge-beacon", "wifi", -10 * time.Second},
		{"unknown transport", "badge-beacon", "other", 0},
		{"foreign listener", "other", "wifi", 0},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/health" {
					posts.Add(1)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"product": fixture.product, "badge": map[string]any{
					"transport": fixture.transport, "seen_at": time.Now().Add(-fixture.age),
				}})
			}))
			defer server.Close()
			t.Setenv("BEACON_URL", server.URL)
			start := time.Now()
			requireHookPassThrough(t, strings.NewReader(`{"session_id":"offline"}`))
			if posts.Load() != 0 {
				t.Fatal("offline badge created an approval gate")
			}
			if time.Since(start) > time.Second {
				t.Fatal("offline badge waited for an approval")
			}
		})
	}
}

func TestBridgeFailuresNeverBecomeDenialsOrRetries(t *testing.T) {
	for _, fixture := range []struct {
		name, endpoint, body string
		status               int
	}{
		{"health error", "/health", "private server error", 500},
		{"invalid health", "/health", "not JSON", 200},
		{"hook error", "/hook", "private server error", 500},
		{"invalid hook JSON", "/hook", "not JSON", 200},
		{"missing id", "/hook", `{}`, 200},
		{"decision error", "/wait-decision", "private server error", 500},
		{"invalid decision JSON", "/wait-decision", "not JSON", 200},
		{"trailing decision bytes", "/wait-decision", `{"decision":"allow"}garbage`, 200},
		{"multiple decisions", "/wait-decision", `{"decision":"allow"}{"decision":"deny"}`, 200},
		{"oversized decision", "/wait-decision", `{"decision":"allow"}` + strings.Repeat(" ", 64*1024), 200},
		{"missing decision", "/wait-decision", `{}`, 200},
		{"unknown decision", "/wait-decision", `{"decision":"unknown"}`, 200},
		{"expired request", "/wait-decision", `{"decision":"expired"}`, 200},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var posts, waits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/hook" {
					posts.Add(1)
				}
				if r.URL.Path == "/wait-decision" {
					waits.Add(1)
					if r.URL.Query().Get("id") != "exact-id" {
						t.Error("decision request changed its ID")
					}
				}
				if r.URL.Path == fixture.endpoint {
					w.WriteHeader(fixture.status)
					_, _ = io.WriteString(w, fixture.body)
				} else if r.URL.Path == "/health" {
					writeHookHealth(w, true)
				} else {
					_, _ = io.WriteString(w, `{"id":"exact-id"}`)
				}
			}))
			defer server.Close()
			t.Setenv("BEACON_URL", server.URL)
			t.Setenv("BEACON_DEBUG", "1")
			var diagnostics bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&diagnostics)
			defer log.SetOutput(previous)
			requireHookPassThrough(t, strings.NewReader(`{"session_id":"failure"}`))
			if posts.Load() > 1 || waits.Load() > 1 {
				t.Fatal("hook retried an approval operation")
			}
			if strings.Contains(diagnostics.String(), "private server error") || strings.Contains(diagnostics.String(), server.URL) {
				t.Fatal("hook diagnostics exposed server content or URL")
			}
		})
	}
}

func TestInvalidWaitConfigurationDoesNotLeavePendingRequest(t *testing.T) {
	var contacts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacts.Add(1) }))
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	t.Setenv("BEACON_WAIT_SECONDS", "invalid")
	requireHookPassThrough(t, strings.NewReader(`{"session_id":"invalid-config"}`))
	if contacts.Load() != 0 {
		t.Fatal("configuration failure created an approval request")
	}
}

func TestHookRedirectsNeverForwardRequests(t *testing.T) {
	for _, endpoint := range []string{"/health", "/hook", "/wait-decision"} {
		for _, status := range []int{301, 302, 303, 307, 308} {
			t.Run(endpoint+"/"+http.StatusText(status), func(t *testing.T) {
				var forwarded atomic.Int32
				destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					forwarded.Add(1)
					_, _ = io.WriteString(w, `{"decision":"allow"}`)
				}))
				defer destination.Close()
				bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == endpoint {
						http.Redirect(w, r, destination.URL+"/different-id", status)
					} else if r.URL.Path == "/health" {
						writeHookHealth(w, true)
					} else {
						_, _ = io.WriteString(w, `{"id":"exact-id"}`)
					}
				}))
				defer bridge.Close()
				t.Setenv("BEACON_URL", bridge.URL)
				t.Setenv("BEACON_DEBUG", "")
				requireHookPassThrough(t, strings.NewReader(`{"session_id":"redirect"}`))
				if forwarded.Load() != 0 {
					t.Fatal("bridge redirect forwarded hook data or a decision request")
				}
			})
		}
	}
}

func TestLostBadgeCancelsWaitAndExpiresExactRequest(t *testing.T) {
	store := beacon.NewStore(time.Minute, 0)
	api := (&beacon.Server{Store: store}).Handler()
	var online atomic.Bool
	online.Store(true)
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			writeHookHealth(w, online.Load())
			return
		}
		if r.URL.Path == "/wait-decision" {
			started <- struct{}{}
		}
		api.ServeHTTP(w, r)
	}))
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	t.Setenv("BEACON_WAIT_SECONDS", "30")
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- hook([]string{"codex", "PermissionRequest"}, strings.NewReader(`{"session_id":"disconnect"}`), &output)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("hook did not start the decision wait")
	}
	id := store.Snapshot().RequestID
	if id == "" {
		t.Fatal("request was not registered")
	}
	online.Store(false)
	select {
	case err := <-done:
		if err != nil || output.String() != "{}\n" {
			t.Fatalf("disconnect changed native policy: %s %v", output.String(), err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("badge loss left the CLI waiting")
	}
	deadline := time.Now().Add(time.Second)
	for store.Snapshot().State == beacon.NeedsApproval && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if store.Snapshot().State == beacon.NeedsApproval || store.Resolve(id, "allow") == nil {
		t.Fatal("disconnected request could still be approved")
	}
}
