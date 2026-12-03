package beacon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func apply(t *testing.T, s *Store, e HookEvent) string {
	t.Helper()
	id, err := s.Apply(e)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSessionCatalogPagingGroupingAndRequestBinding(t *testing.T) {
	s := NewStore(0, 0)
	for _, group := range []struct {
		agent string
		count int
	}{{"codex", 9}, {"copilot", 5}} {
		for i := 0; i < group.count; i++ {
			apply(t, s, HookEvent{Agent: group.agent, Event: "SessionStart", SessionID: fmt.Sprintf("%s-%d", group.agent, i), Project: "/private/project/badge-beacon", Mode: ModeInteractive})
		}
	}
	for i := 0; i < 3; i++ {
		apply(t, s, HookEvent{Agent: "codex", Event: "SessionStart", SessionID: fmt.Sprintf("unattended-%d", i), Mode: ModeUnattended})
	}
	first := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "codex-0", Summary: "first"})
	second := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "codex-0", Summary: "second"})
	third := apply(t, s, HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "copilot-0", Summary: "third"})
	initial := s.Display(DisplayQuery{View: "sessions"})
	if initial.Catalog.Total != 14 || initial.Catalog.Pages != 4 || len(initial.Catalog.Sessions) != 4 {
		t.Fatalf("catalog: %+v", initial.Catalog)
	}
	groups := initial.Catalog.Groups
	if groups[0].Name != "OpenAI Codex" || groups[0].Sessions != 9 || groups[0].Pending != 2 || groups[1].Name != "GitHub Copilot" || groups[1].Sessions != 5 || groups[1].Pending != 1 {
		t.Fatalf("groups: %+v", groups)
	}
	seen, labels := map[string]bool{}, map[string]bool{}
	for page := 0; page < 4; page++ {
		view := s.Display(DisplayQuery{View: "sessions", Page: page})
		for _, row := range view.Catalog.Sessions {
			if seen[row.Key] || labels[row.Label] {
				t.Fatal("duplicate session identity or label across pages")
			}
			seen[row.Key], labels[row.Label] = true, true
			if row.Project != "badge-beacon" {
				t.Fatalf("project leaked its full path: %q", row.Project)
			}
		}
	}
	if len(seen) != 14 {
		t.Fatal("paging lost sessions")
	}
	approvals := s.Display(DisplayQuery{View: "approvals"})
	if approvals.Catalog.Total != 2 || approvals.Catalog.Sessions[0].Pending != 2 || approvals.Catalog.Sessions[0].RequestID != first {
		t.Fatalf("approval rows: %+v", approvals.Catalog)
	}
	selected := s.Display(DisplayQuery{RequestID: third, Query: 9})
	if selected.RequestID != third || selected.SessionID != "copilot-0" || selected.Query != 9 || selected.State != NeedsApproval {
		t.Fatalf("selected request: %+v", selected)
	}
	if s.Snapshot().RequestID != first {
		t.Fatal("another client's selector changed the queue head")
	}
	if err := s.Resolve(first, "deny"); err != nil {
		t.Fatal(err)
	}
	if s.Snapshot().RequestID != second {
		t.Fatal("resolved request changed a different session")
	}
	resolved := s.Display(DisplayQuery{RequestID: first, Query: 10})
	if resolved.RequestID != first || resolved.State != Denied || resolved.Query != 10 {
		t.Fatal("result lost its own binding")
	}
	missing := s.Display(DisplayQuery{RequestID: "no-longer-present", Query: 11})
	if missing.RequestID != "no-longer-present" || missing.State != Expired || missing.Query != 11 {
		t.Fatalf("missing request retargeted: %+v", missing)
	}
}

func TestPermissionModesPreserveEvidenceAndPendingOverridesFilter(t *testing.T) {
	s := NewStore(0, 0)
	apply(t, s, HookEvent{Agent: "copilot", Event: "sessionStart", SessionID: "automatic", Mode: ModeUnattended})
	// Status hooks never ask for a decision, including old running CLI sessions.
	if id := apply(t, s, HookEvent{Agent: "copilot", Event: "preToolUse", SessionID: "automatic"}); id != "" {
		t.Fatal("status hook created a request")
	}
	if s.Display(DisplayQuery{View: "sessions"}).Catalog.Total != 0 {
		t.Fatal("missing metadata forgot unattended evidence")
	}
	unknown := apply(t, s, HookEvent{Agent: "codex", Event: "SessionStart", SessionID: "unknown"})
	if unknown != "" {
		t.Fatal("session start asked for approval")
	}
	catalog := s.Display(DisplayQuery{View: "sessions"}).Catalog
	if catalog.Total != 1 || catalog.Sessions[0].Mode != ModeUnknown {
		t.Fatal("unknown permissions were guessed")
	}
	id := apply(t, s, HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "automatic"})
	catalog = s.Display(DisplayQuery{View: "approvals"}).Catalog
	if catalog.Total != 1 || catalog.Sessions[0].RequestID != id || catalog.Sessions[0].Mode != ModeUnattended {
		t.Fatal("actual pending request was hidden by prior evidence")
	}
	if err := s.Resolve(id, "allow"); err != nil {
		t.Fatal(err)
	}
	if s.Display(DisplayQuery{View: "sessions"}).Catalog.Total != 1 {
		t.Fatal("unattended session remained after its request finished")
	}
}

func TestExpiredRequestsAndClosedSessionsNeverBecomeDenials(t *testing.T) {
	s := NewStore(0, 0)
	first := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "first"})
	second := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "second"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	decision, err := s.Wait(ctx, first)
	if decision != "expired" || !errors.Is(err, ErrExpired) {
		t.Fatalf("cancel: %q %v", decision, err)
	}
	expired := s.Display(DisplayQuery{RequestID: first})
	if expired.State != Expired || expired.RequestID != first {
		t.Fatalf("expired selected request: %+v", expired)
	}
	if s.Snapshot().RequestID != second {
		t.Fatal("timeout cancelled a different request")
	}
	for _, row := range s.Display(DisplayQuery{View: "sessions"}).Catalog.Sessions {
		if row.Label == expired.Label && (row.State != Expired || row.Pending != 0) {
			t.Fatal("expired session falsely appears working or pending")
		}
	}
	if err := s.Resolve(first, "allow"); !errors.Is(err, ErrNoPending) {
		t.Fatal("expired ID accepted a decision")
	}
	apply(t, s, HookEvent{Agent: "codex", Event: "SessionEnd", SessionID: "second"})
	decision, err = s.Wait(context.Background(), second)
	if decision != "expired" || !errors.Is(err, ErrExpired) {
		t.Fatalf("closed session: %q %v", decision, err)
	}
	if s.sessions["codex:second"] != nil || s.Display(DisplayQuery{View: "sessions"}).Catalog.Total != 1 {
		t.Fatal("closed session remains")
	}
}

func TestStaleActivityRetentionAndBoundedOrphans(t *testing.T) {
	s := NewStore(0, 0)
	clock := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	apply(t, s, HookEvent{Agent: "codex", Event: "SessionStart", SessionID: "idle"})
	apply(t, s, HookEvent{Agent: "codex", Event: "Stop", SessionID: "idle"})
	clock = clock.Add(SessionStaleAfter + time.Second)
	row := s.Display(DisplayQuery{View: "sessions"}).Catalog.Sessions[0]
	if !row.Stale || row.State != Idle {
		t.Fatalf("last activity: %+v", row)
	}
	clock = clock.Add(SessionRetention)
	if s.Display(DisplayQuery{View: "sessions"}).Catalog.Total != 0 || len(s.sessions) != 0 {
		t.Fatal("stale session was never removed")
	}
	for i := 0; i < MaxSessions+20; i++ {
		apply(t, s, HookEvent{Agent: "codex", Event: "SessionStart", SessionID: fmt.Sprintf("session-%d", i)})
	}
	if len(s.sessions) > MaxSessions {
		t.Fatal("session map is unbounded")
	}
	for i := 0; i < MaxCompletedRequests+40; i++ {
		id := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "repeated"})
		s.expire(id) // A helper may post a request and exit before opening a waiter.
	}
	if len(s.requests) > MaxCompletedRequests {
		t.Fatal("orphan request results are unbounded")
	}
	clock = clock.Add(ResultRetention + time.Second)
	_ = s.Display(DisplayQuery{})
	if len(s.requests) != 0 {
		t.Fatal("expired results were retained forever")
	}
}

func TestPendingCapacityCannotRetargetRequests(t *testing.T) {
	s := NewStore(0, 0)
	first := ""
	for i := 0; i < MaxPendingRequests; i++ {
		id := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: fmt.Sprintf("pending-%d", i)})
		if first == "" {
			first = id
		}
	}
	id, err := s.Apply(HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "overflow"})
	if id != "" || !errors.Is(err, ErrCapacity) || len(s.queue) != MaxPendingRequests || s.Snapshot().RequestID != first {
		t.Fatal("capacity failure changed an existing request")
	}
}

func TestDisplayBudgetIncludesEscapedUnicodeAndUSBEnvelope(t *testing.T) {
	s := NewStore(0, 0)
	ids := []string{}
	for i := 0; i < MaxPendingRequests; i++ {
		id := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: strings.Repeat("s", 120) + fmt.Sprintf("-%03d", i), Project: "/private/" + strings.Repeat("<>&\u2028", 80), Tool: strings.Repeat("<>&", 60), Summary: strings.Repeat("<>&\u2028\u2029", 100)})
		ids = append(ids, id)
	}
	for page := 0; page < MaxPendingRequests/DisplayPageSize; page++ {
		snap := s.Display(DisplayQuery{View: "approvals", Page: page, RequestID: ids[len(ids)-1], Query: 2147483647})
		encoded, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded) > MaxDisplayBytes || !snap.Truncated || len(snap.Catalog.Sessions) != DisplayPageSize {
			t.Fatalf("display budget=%d rows=%d truncated=%v", len(encoded), len(snap.Catalog.Sessions), snap.Truncated)
		}
		var wire bytes.Buffer
		if err := serialWrite(&wire, map[string]any{"type": "state", "state": snap}); err != nil {
			t.Fatal(err)
		}
		if wire.Len() > 4096 {
			t.Fatalf("USB envelope=%d", wire.Len())
		}
		if bytes.Contains(encoded, []byte("/private/")) {
			t.Fatal("project exposed its full path")
		}
	}
}

func TestConcurrentDisplaySelectionAndDecisions(t *testing.T) {
	s := NewStore(0, 0)
	ids := make([]string, 32)
	for i := range ids {
		ids[i] = apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: fmt.Sprintf("concurrent-%d", i)})
	}
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for i := 0; i < 100; i++ {
			snap := s.Display(DisplayQuery{View: "sessions", Page: i % 8, RequestID: ids[i%len(ids)], Query: i})
			if snap.RequestID != ids[i%len(ids)] || snap.Query != i {
				t.Errorf("selector crossed clients")
			}
			_, _ = json.Marshal(snap)
		}
	}()
	for i, id := range ids {
		decision := "allow"
		if i%2 == 0 {
			decision = "deny"
		}
		if err := s.Resolve(id, decision); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Wait(context.Background(), id); err != nil || got != decision {
			t.Fatalf("wrong request verdict: %q %v", got, err)
		}
	}
	workers.Wait()
}

func TestInvalidIdentifiersAreRejectedWithoutSessionAllocation(t *testing.T) {
	s := NewStore(0, 0)
	for _, id := range []string{"", strings.Repeat("x", 129), "newline\nidentity", "bad\x00identity", "format\u202eidentity"} {
		if _, err := s.Apply(HookEvent{Agent: "codex", Event: "SessionStart", SessionID: id}); err == nil {
			t.Fatalf("accepted invalid identifier %q", id)
		}
	}
	if len(s.sessions) != 0 {
		t.Fatal("invalid input allocated sessions")
	}
}

func TestOrdinarySessionOrderDoesNotJumpOnHookActivity(t *testing.T) {
	s := NewStore(0, 0)
	clock := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	for i := 0; i < 8; i++ {
		apply(t, s, HookEvent{Agent: "codex", Event: "SessionStart", SessionID: fmt.Sprintf("stable-%d", i)})
		clock = clock.Add(time.Second)
	}
	before := s.Display(DisplayQuery{View: "sessions", Page: 0}).Catalog.Sessions
	clock = clock.Add(time.Minute)
	apply(t, s, HookEvent{Agent: "codex", Event: "PreToolUse", SessionID: "stable-7"})
	after := s.Display(DisplayQuery{View: "sessions", Page: 0}).Catalog.Sessions
	for i := range before {
		if before[i].Key != after[i].Key {
			t.Fatal("ordinary hook moved rows between pages")
		}
	}
	pending := apply(t, s, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "stable-7"})
	after = s.Display(DisplayQuery{View: "sessions", Page: 0}).Catalog.Sessions
	if after[0].RequestID != pending {
		t.Fatal("stable ordering suppressed pending priority")
	}
}
