package beacon

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestApprovalLifecycle(t *testing.T) {
	s := NewStore(time.Second, 25*time.Millisecond)
	if got := s.Snapshot().State; got != Idle {
		t.Fatalf("initial state = %s", got)
	}
	start := HookEvent{Agent: "copilot", Event: "sessionStart", SessionID: "one"}
	if _, err := s.Apply(start); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().State; got != Working {
		t.Fatalf("session start = %s", got)
	}
	id, err := s.Apply(HookEvent{
		Agent: "copilot", Event: "permissionRequest", SessionID: "one",
		Tool: "bash", Summary: "git status",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot(); got.State != NeedsApproval || got.RequestID != id || got.Summary != "git status" {
		t.Fatalf("pending snapshot = %+v", got)
	}
	result := make(chan string, 1)
	go func() {
		decision, waitErr := s.Wait(context.Background(), id)
		if waitErr != nil {
			result <- waitErr.Error()
			return
		}
		result <- decision
	}()
	if err := s.Resolve(id, "allow"); err != nil {
		t.Fatal(err)
	}
	if got := <-result; got != "allow" {
		t.Fatalf("decision = %q", got)
	}
	if _, err := s.Apply(HookEvent{Agent: "copilot", Event: "postToolUse", SessionID: "one"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().State; got != Approved {
		t.Fatalf("approval transition was lost: %s", got)
	}
	time.Sleep(35 * time.Millisecond)
	if got := s.Snapshot().State; got != Working {
		t.Fatalf("after transition = %s", got)
	}
	if _, err := s.Apply(HookEvent{Agent: "copilot", Event: "agentStop", SessionID: "one"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().State; got != Done {
		t.Fatalf("agent stop = %s", got)
	}
}

func TestConcurrentRequestsKeepTheirDecisions(t *testing.T) {
	s := NewStore(time.Second, 0)
	first, _ := s.Apply(HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "a", Summary: "first"})
	second, _ := s.Apply(HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "b", Summary: "second"})
	if got := s.Snapshot().RequestID; got != first {
		t.Fatalf("first displayed id = %s", got)
	}
	if err := s.Resolve(first, "deny"); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().RequestID; got != second {
		t.Fatalf("second displayed id = %s", got)
	}
	if err := s.Resolve(first, "allow"); !errors.Is(err, ErrNoPending) {
		t.Fatalf("duplicate decision = %v", err)
	}
	if err := s.Resolve("", "allow"); !errors.Is(err, ErrNoPending) {
		t.Fatalf("missing ID was accepted: %v", err)
	}
	if s.Snapshot().RequestID != second {
		t.Fatal("missing ID changed the current request")
	}
	if err := s.Resolve(second, "allow"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{first: "deny", second: "allow"} {
		got, err := s.Wait(context.Background(), id)
		if err != nil || got != want {
			t.Fatalf("wait %s = %q, %v; want %q", id, got, err, want)
		}
	}
}

func TestApprovalIDCannotBeReusedAfterRestart(t *testing.T) {
	event := HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "one"}
	first, err := NewStore(time.Second, 0).Apply(event)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewStore(time.Second, 0)
	second, err := restarted.Apply(event)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("approval ID was reused")
	}
	if err := restarted.Resolve(first, "allow"); !errors.Is(err, ErrNoPending) {
		t.Fatalf("stale decision = %v", err)
	}
	if restarted.Snapshot().RequestID != second {
		t.Fatal("stale decision changed the new approval")
	}
}

func TestTimeoutAndFailureAreDistinct(t *testing.T) {
	s := NewStore(15*time.Millisecond, 0)
	id, _ := s.Apply(HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "x"})
	decision, err := s.Wait(context.Background(), id)
	if !errors.Is(err, ErrExpired) || decision != "expired" {
		t.Fatalf("expired request = %q, %v", decision, err)
	}
	if got := s.Snapshot().State; got != Expired {
		t.Fatalf("expired state = %s", got)
	}
	if _, err := s.Apply(HookEvent{Agent: "copilot", Event: "postToolUseFailure", SessionID: "y"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(HookEvent{Agent: "copilot", Event: "agentStop", SessionID: "y"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().State; got != Failed {
		t.Fatalf("failure overwritten at stop: %s", got)
	}
}

func TestSessionEndCancelsPending(t *testing.T) {
	s := NewStore(time.Second, 0)
	id, _ := s.Apply(HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "gone"})
	_, _ = s.Apply(HookEvent{Agent: "copilot", Event: "sessionEnd", SessionID: "gone"})
	decision, err := s.Wait(context.Background(), id)
	if !errors.Is(err, ErrExpired) || decision != "expired" || s.Snapshot().State != Done {
		t.Fatalf("ended session: decision %q, err %v, state %s", decision, err, s.Snapshot().State)
	}
}

func TestSessionProgressCancelsPending(t *testing.T) {
	for _, tt := range []struct {
		name, agent, reqEvent, nextEvent string
		wantState                        Status
	}{
		{"copilot terminal approved", "copilot", "permissionRequest", "postToolUse", Working},
		{"codex terminal approved", "codex", "PermissionRequest", "PostToolUse", Working},
		{"copilot turn stopped", "copilot", "permissionRequest", "agentStop", Done},
		{"codex turn stopped", "codex", "PermissionRequest", "Stop", Done},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := NewStore(time.Second, 25*time.Millisecond)
			id, err := s.Apply(HookEvent{Agent: tt.agent, Event: tt.reqEvent, SessionID: "s1", Tool: "bash", Summary: "echo hi"})
			if err != nil {
				t.Fatal(err)
			}
			if s.Snapshot().State != NeedsApproval {
				t.Fatalf("expected needs-approval, got %s", s.Snapshot().State)
			}
			if _, err := s.Apply(HookEvent{Agent: tt.agent, Event: tt.nextEvent, SessionID: "s1", Tool: "bash"}); err != nil {
				t.Fatal(err)
			}
			decision, waitErr := s.Wait(context.Background(), id)
			if !errors.Is(waitErr, ErrExpired) || decision != "expired" {
				t.Fatalf("expected expired pending request, got %q, %v", decision, waitErr)
			}
			if got := s.Snapshot().State; got != tt.wantState {
				t.Fatalf("badge state = %s; want %s", got, tt.wantState)
			}
		})
	}
}
