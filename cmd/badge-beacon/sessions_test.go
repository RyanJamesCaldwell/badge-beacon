package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionsReadsEveryPageAndGroupsCLIs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("view") != "sessions" {
			t.Errorf("wrong view: %s", r.URL)
		}
		if r.URL.Query().Get("page") == "0" {
			_, _ = w.Write([]byte(`{"catalog":{"pages":2,"groups":[],"sessions":[{"key":"a","agent":"codex","label":"ab12","project":"repo-one","state":"needs-approval","mode":"interactive","pending":1}]}}`))
		} else {
			_, _ = w.Write([]byte(`{"catalog":{"pages":2,"groups":[],"sessions":[{"key":"b","agent":"copilot","label":"cd34","project":"repo-two","state":"working","mode":"unknown","pending":0}]}}`))
		}
	}))
	defer server.Close()
	t.Setenv("BEACON_URL", server.URL)
	var out bytes.Buffer
	if err := listSessions(nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"OpenAI Codex: 1 sessions, 1 pending", "GitHub Copilot: 1 sessions, 0 pending", "repo-one", "repo-two"} {
		if !strings.Contains(out.String(), s) {
			t.Fatalf("missing %q in %s", s, out.String())
		}
	}
	out.Reset()
	if err := listSessions([]string{"--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"total":2`) {
		t.Fatal(out.String())
	}
}
