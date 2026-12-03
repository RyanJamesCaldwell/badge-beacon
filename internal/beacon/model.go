package beacon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type Status string

const (
	Idle          Status = "idle"
	Working       Status = "working"
	NeedsApproval Status = "needs-approval"
	Approved      Status = "approved"
	Denied        Status = "denied"
	Expired       Status = "expired"
	Done          Status = "done"
	Failed        Status = "failed"
)

const (
	ModeUnknown          = "unknown"
	ModeInteractive      = "interactive"
	ModeUnattended       = "unattended"
	SessionStaleAfter    = 5 * time.Minute
	SessionRetention     = 30 * time.Minute
	ResultRetention      = time.Minute
	MaxSessions          = 256
	MaxPendingRequests   = 128
	MaxCompletedRequests = 256
)

type Snapshot struct {
	Agent     string    `json:"agent"`
	State     Status    `json:"state"`
	Tool      string    `json:"tool,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Project   string    `json:"project,omitempty"`
	Label     string    `json:"label,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
	Catalog   *Catalog  `json:"catalog,omitempty"`
	Query     int       `json:"query,omitempty"`
}

type HookEvent struct {
	Agent     string `json:"agent"`
	Event     string `json:"event"`
	SessionID string `json:"session_id"`
	Tool      string `json:"tool,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Project   string `json:"project,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Failed    bool   `json:"failed,omitempty"`
}

// SessionKey is the opaque catalog identity shared by native hook observers.
func SessionKey(agent, id string) string {
	digest := sha256.Sum256([]byte(agent + ":" + id))
	return hex.EncodeToString(digest[:12])
}

type session struct {
	agent, id, key, label, project, mode string
	started, updated                     time.Time
	state                                Status
}

type request struct {
	snapshot Snapshot
	decision string
	done     chan struct{}
	timer    *time.Timer
	finished time.Time
	waiters  int
	postSeen bool
}

var (
	ErrNoPending       = errors.New("no matching pending approval")
	ErrInvalidDecision = errors.New("decision must be allow or deny")
	ErrUnknownRequest  = errors.New("unknown approval request")
	ErrExpired         = errors.New("approval expired; check the CLI")
	ErrCapacity        = errors.New("too many active Beacon sessions or approval requests")
)

// Store owns session evidence, request identity, and result lifetime. UI selection
// is a query, never mutable server state shared by multiple badge clients.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*session
	requests map[string]*request
	queue    []string
	latest   Snapshot
	flash    Snapshot
	flashEnd time.Time
	ttl      time.Duration
	flashFor time.Duration
	now      func() time.Time
}

func NewStore(ttl, flashFor time.Duration) *Store {
	now := time.Now().UTC()
	return &Store{
		sessions: make(map[string]*session), requests: make(map[string]*request),
		latest: Snapshot{State: Idle, StartedAt: now, UpdatedAt: now},
		ttl:    ttl, flashFor: flashFor, now: func() time.Time { return time.Now().UTC() },
	}
}

func isApproval(e HookEvent) bool {
	return (e.Agent == "copilot" && (e.Event == "permissionRequest" || e.Event == "PermissionRequest")) ||
		(e.Agent == "codex" && e.Event == "PermissionRequest")
}

func validSessionID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	// Native CLI identifiers are printable ASCII identifiers. Constrain their
	// wire cost without truncating an identity into another identity.
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.:/", c)) {
			return false
		}
	}
	return true
}

func validMode(mode string) bool {
	return mode == "" || mode == ModeUnknown || mode == ModeInteractive || mode == ModeUnattended
}

func (s *Store) Apply(e HookEvent) (string, error) {
	if e.Agent != "copilot" && e.Agent != "codex" {
		return "", fmt.Errorf("unknown agent %q", e.Agent)
	}
	if !validSessionID(e.SessionID) {
		return "", errors.New("session_id must be a printable identifier of at most 128 bytes")
	}
	if !validMode(e.Mode) {
		return "", errors.New("mode must be interactive, unattended, or unknown")
	}
	switch e.Event {
	case "sessionStart", "sessionEnd", "userPromptSubmitted", "preToolUse", "permissionRequest",
		"postToolUse", "postToolUseFailure", "agentStop", "errorOccurred",
		"SessionStart", "SessionEnd", "UserPromptSubmit", "PreToolUse", "PermissionRequest", "PostToolUse", "Stop":
	default:
		return "", fmt.Errorf("unsupported hook event %q", e.Event)
	}
	e.Tool = cleanSummary(e.Tool, 24)
	summary := cleanSummary(e.Summary, 96)
	e.Truncated = e.Truncated || summary != cleanSummary(e.Summary, -1)
	e.Summary = summary
	e.Project = projectName(e.Project)
	now := s.now()
	key := e.Agent + ":" + e.SessionID
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked(now)
	sess := s.sessions[key]
	if sess == nil {
		// A late SessionEnd must not manufacture a new session row.
		if e.Event == "sessionEnd" || e.Event == "SessionEnd" {
			return "", nil
		}
		if len(s.sessions) >= MaxSessions && !s.evictIdleSessionLocked() {
			return "", ErrCapacity
		}
		opaque := SessionKey(e.Agent, e.SessionID)
		label := opaque[:6]
		for width := 6; width <= len(opaque); width += 2 {
			label = opaque[:width]
			collision := false
			for _, other := range s.sessions {
				if other.label == label {
					collision = true
					break
				}
			}
			if !collision {
				break
			}
		}
		sess = &session{agent: e.Agent, id: e.SessionID, key: opaque, label: label, mode: ModeUnknown, started: now, updated: now, state: Working}
		s.sessions[key] = sess
	}
	sess.updated = now
	if e.Project != "" {
		sess.project = e.Project
	}
	if e.Mode != "" {
		sess.mode = e.Mode
	}

	approval := isApproval(e)
	if approval {
		if len(s.queue) >= MaxPendingRequests {
			return "", ErrCapacity
		}
		var bytes [16]byte
		if _, err := rand.Read(bytes[:]); err != nil {
			return "", err
		}
		id := hex.EncodeToString(bytes[:])
		sess.state = Working
		snap := snapshotForSession(sess, NeedsApproval, now)
		snap.RequestID, snap.Tool, snap.Summary, snap.Truncated = id, e.Tool, e.Summary, e.Truncated
		req := &request{snapshot: snap, done: make(chan struct{})}
		s.requests[id] = req
		s.queue = append(s.queue, id)
		if s.ttl > 0 {
			req.timer = time.AfterFunc(s.ttl, func() { s.expire(id) })
		}
		return id, nil
	}

	state := Working
	switch e.Event {
	case "sessionStart", "SessionStart":
		sess.started = now
		sess.state = Working
	case "userPromptSubmitted", "UserPromptSubmit":
		s.cancelSessionPendingLocked(e.Agent, e.SessionID, now)
		sess.state = Working
	case "agentStop", "Stop":
		s.cancelSessionPendingLocked(e.Agent, e.SessionID, now)
		if sess.state == Failed {
			state = Failed
		} else {
			state = Done
			sess.state = Idle
		}
	case "sessionEnd", "SessionEnd":
		s.cancelSessionPendingLocked(e.Agent, e.SessionID, now)
		state = Done
		if sess.state == Failed {
			state = Failed
		}
		delete(s.sessions, key)
	case "postToolUse", "PostToolUse":
		s.cancelPendingOnToolDoneLocked(e.Agent, e.SessionID, e.Tool, now)
		if e.Failed {
			sess.state = Failed
			state = Failed
		} else {
			sess.state = Working
		}
	case "postToolUseFailure", "errorOccurred":
		s.cancelPendingOnToolDoneLocked(e.Agent, e.SessionID, e.Tool, now)
		sess.state = Failed
		state = Failed
	default:
		if e.Failed {
			sess.state = Failed
			state = Failed
		} else {
			sess.state = Working
		}
	}
	s.latest = snapshotForSession(sess, state, now)
	s.latest.Tool, s.latest.Summary, s.latest.Truncated = e.Tool, e.Summary, e.Truncated
	return "", nil
}

func snapshotForSession(sess *session, state Status, now time.Time) Snapshot {
	return Snapshot{Agent: sess.agent, State: state, SessionID: sess.id, StartedAt: sess.started, UpdatedAt: now, Project: sess.project, Label: sess.label}
}

func (s *Store) Snapshot() Snapshot { return s.Display(DisplayQuery{}) }

func (s *Store) Resolve(id, decision string) error {
	if decision != "allow" && decision != "deny" {
		return ErrInvalidDecision
	}
	if id == "" {
		return ErrNoPending
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.cleanupLocked(now)
	return s.finishLocked(id, decision, now)
}

func (s *Store) finishLocked(id, decision string, now time.Time) error {
	p := s.requests[id]
	if p == nil || p.decision != "" {
		return ErrNoPending
	}
	p.decision, p.finished = decision, now
	if p.timer != nil {
		p.timer.Stop()
	}
	for i, queued := range s.queue {
		if queued == id {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			break
		}
	}
	switch decision {
	case "allow":
		p.snapshot.State = Approved
	case "deny":
		p.snapshot.State = Denied
	default:
		p.snapshot.State = Expired
		if sess := s.sessions[p.snapshot.Agent+":"+p.snapshot.SessionID]; sess != nil {
			sess.state = Expired
		}
	}
	p.snapshot.UpdatedAt = now
	s.flash = p.snapshot
	s.flashEnd = now.Add(s.flashFor)
	s.latest = s.flash
	close(p.done)
	s.pruneResultsLocked(now)
	return nil
}

func (s *Store) cancelPendingLocked(id string, now time.Time) {
	p := s.requests[id]
	if p == nil || p.decision != "" {
		return
	}
	p.decision, p.finished = "expired", now
	if p.timer != nil {
		p.timer.Stop()
	}
	for i, queued := range s.queue {
		if queued == id {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			break
		}
	}
	p.snapshot.State = Expired
	p.snapshot.UpdatedAt = now
	close(p.done)
	s.pruneResultsLocked(now)
}

func (s *Store) cancelSessionPendingLocked(agent, sessionID string, now time.Time) {
	for _, id := range append([]string(nil), s.queue...) {
		p := s.requests[id]
		if p != nil && p.snapshot.Agent == agent && p.snapshot.SessionID == sessionID {
			s.cancelPendingLocked(id, now)
		}
	}
}

func (s *Store) cancelPendingOnToolDoneLocked(agent, sessionID, tool string, now time.Time) {
	// If a badge-approved request for this session has not yet been matched to a
	// tool completion event, consume that match instead of cancelling a sibling
	// concurrent approval.
	var matched *request
	for _, p := range s.requests {
		if p.decision != "allow" || p.postSeen || p.snapshot.Agent != agent || p.snapshot.SessionID != sessionID {
			continue
		}
		if tool != "" && p.snapshot.Tool != "" && p.snapshot.Tool != tool {
			continue
		}
		if matched == nil || p.finished.Before(matched.finished) {
			matched = p
		}
	}
	if matched != nil {
		matched.postSeen = true
		return
	}
	for _, id := range append([]string(nil), s.queue...) {
		p := s.requests[id]
		if p == nil || p.snapshot.Agent != agent || p.snapshot.SessionID != sessionID {
			continue
		}
		if tool != "" && p.snapshot.Tool != "" && p.snapshot.Tool != tool {
			continue
		}
		s.cancelPendingLocked(id, now)
		return
	}
}

func (s *Store) expire(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	_ = s.finishLocked(id, "expired", now)
	s.cleanupLocked(now)
}

func (s *Store) Wait(ctx context.Context, id string) (string, error) {
	s.mu.Lock()
	s.cleanupLocked(s.now())
	p := s.requests[id]
	if p == nil {
		s.mu.Unlock()
		return "", ErrUnknownRequest
	}
	p.waiters++
	s.mu.Unlock()
	select {
	case <-p.done:
	case <-ctx.Done():
		s.expire(id)
	}
	s.mu.Lock()
	p.waiters--
	decision := p.decision
	s.pruneResultsLocked(s.now())
	s.mu.Unlock()
	if decision == "expired" {
		return decision, ErrExpired
	}
	if decision == "" {
		return "", ctx.Err()
	}
	return decision, nil
}

func (s *Store) pendingForLocked(sess *session) (int, string) {
	count, first := 0, ""
	for _, id := range s.queue {
		p := s.requests[id]
		if p.snapshot.Agent == sess.agent && p.snapshot.SessionID == sess.id {
			count++
			if first == "" {
				first = id
			}
		}
	}
	return count, first
}

func (s *Store) evictIdleSessionLocked() bool {
	var oldestKey string
	var oldest *session
	for key, sess := range s.sessions {
		count, _ := s.pendingForLocked(sess)
		if count > 0 {
			continue
		}
		if oldest == nil || sess.updated.Before(oldest.updated) || sess.updated.Equal(oldest.updated) && key < oldestKey {
			oldestKey, oldest = key, sess
		}
	}
	if oldest == nil {
		return false
	}
	delete(s.sessions, oldestKey)
	return true
}

func (s *Store) cleanupLocked(now time.Time) {
	for key, sess := range s.sessions {
		if now.Sub(sess.updated) >= SessionRetention {
			if count, _ := s.pendingForLocked(sess); count == 0 {
				delete(s.sessions, key)
			}
		}
	}
	s.pruneResultsLocked(now)
}

func (s *Store) pruneResultsLocked(now time.Time) {
	type completed struct {
		id string
		at time.Time
	}
	var results []completed
	for id, p := range s.requests {
		if p.decision == "" || p.waiters > 0 {
			continue
		}
		if now.Sub(p.finished) >= ResultRetention {
			delete(s.requests, id)
			continue
		}
		results = append(results, completed{id, p.finished})
	}
	if len(results) <= MaxCompletedRequests {
		return
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].at.Equal(results[j].at) {
			return results[i].id < results[j].id
		}
		return results[i].at.Before(results[j].at)
	})
	for _, entry := range results[:len(results)-MaxCompletedRequests] {
		delete(s.requests, entry.id)
	}
}
