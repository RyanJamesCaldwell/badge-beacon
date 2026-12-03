package beacon

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const DisplayPageSize = 4

// Leave room for the USB envelope and headers within the firmware's 4096-byte budget.
const MaxDisplayBytes = 3500

type DisplayQuery struct {
	View      string
	Page      int
	RequestID string
	Query     int
}

func validDisplayQuery(q DisplayQuery) bool {
	return (q.View == "" || q.View == "approvals" || q.View == "sessions") && q.Page >= 0 && q.Page <= 2147483647 && q.Query >= 0 && q.Query <= 2147483647 && (q.RequestID == "" || len(q.RequestID) <= 64 && validSessionID(q.RequestID))
}

type Catalog struct {
	View     string       `json:"view"`
	Page     int          `json:"page"`
	Pages    int          `json:"pages"`
	Total    int          `json:"total"`
	Groups   []Group      `json:"groups"`
	Sessions []SessionRow `json:"sessions"`
}

type Group struct {
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Sessions int    `json:"sessions"`
	Pending  int    `json:"pending"`
}

type SessionRow struct {
	Key       string `json:"key"`
	Agent     string `json:"agent"`
	Label     string `json:"label"`
	Project   string `json:"project"`
	State     Status `json:"state"`
	Mode      string `json:"mode"`
	Pending   int    `json:"pending"`
	RequestID string `json:"request_id,omitempty"`
	Stale     bool   `json:"stale"`
}

func AgentName(agent string) string {
	switch agent {
	case "codex":
		return "OpenAI Codex"
	case "copilot":
		return "GitHub Copilot"
	}
	return "Unknown CLI"
}

func projectName(path string) string {
	path = strings.TrimRight(strings.TrimSpace(path), "/\\")
	if i := strings.LastIndexAny(path, "/\\"); i >= 0 {
		path = path[i+1:]
	}
	if path == "." || path == ".." {
		return ""
	}
	return cleanSummary(path, 20)
}

func (s *Store) Display(q DisplayQuery) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.cleanupLocked(now)
	snap := s.latest
	if q.RequestID != "" {
		if p := s.requests[q.RequestID]; p != nil {
			snap = p.snapshot
		} else {
			id := q.RequestID
			if len(id) > 64 {
				id = ""
			}
			snap = Snapshot{State: Expired, RequestID: id, UpdatedAt: now, StartedAt: now}
		}
	} else if len(s.queue) > 0 {
		snap = s.requests[s.queue[0]].snapshot
	} else if now.Before(s.flashEnd) {
		snap = s.flash
	}
	snap.Catalog = s.catalogLocked(q, now)
	snap.Query = q.Query
	fitDisplay(&snap)
	return snap
}

func (s *Store) catalogLocked(q DisplayQuery, now time.Time) *Catalog {
	view := q.View
	if view != "sessions" {
		view = "approvals"
	}
	groups := []Group{{Agent: "codex", Name: AgentName("codex")}, {Agent: "copilot", Name: AgentName("copilot")}}
	type visible struct {
		sess       *session
		pending    int
		first      string
		queueOrder int
	}
	order := map[string]int{}
	for i, id := range s.queue {
		order[id] = i
	}
	var sessions []visible
	for _, sess := range s.sessions {
		pending, first := s.pendingForLocked(sess)
		if sess.mode == ModeUnattended && pending == 0 {
			continue
		}
		group := 0
		if sess.agent == "copilot" {
			group = 1
		}
		groups[group].Sessions++
		groups[group].Pending += pending
		if view == "approvals" && pending == 0 {
			continue
		}
		sessions = append(sessions, visible{sess, pending, first, order[first]})
	}
	sort.Slice(sessions, func(i, j int) bool {
		a, b := sessions[i], sessions[j]
		if a.sess.agent != b.sess.agent {
			return a.sess.agent < b.sess.agent
		}
		if (a.pending > 0) != (b.pending > 0) {
			return a.pending > 0
		}
		if a.pending > 0 && a.queueOrder != b.queueOrder {
			return a.queueOrder < b.queueOrder
		}
		if !a.sess.started.Equal(b.sess.started) {
			return a.sess.started.Before(b.sess.started)
		}
		return a.sess.key < b.sess.key
	})
	total := len(sessions)
	pages := (total + DisplayPageSize - 1) / DisplayPageSize
	if pages == 0 {
		pages = 1
	}
	page := q.Page
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	start, end := page*DisplayPageSize, (page+1)*DisplayPageSize
	if end > total {
		end = total
	}
	rows := make([]SessionRow, 0, end-start)
	for _, entry := range sessions[start:end] {
		sess := entry.sess
		state := sess.state
		if entry.pending > 0 {
			state = NeedsApproval
		}
		rows = append(rows, SessionRow{Key: sess.key, Agent: sess.agent, Label: sess.label, Project: sess.project, State: state, Mode: sess.mode, Pending: entry.pending, RequestID: entry.first, Stale: entry.pending == 0 && now.Sub(sess.updated) >= SessionStaleAfter})
	}
	return &Catalog{View: view, Page: page, Pages: pages, Total: total, Groups: groups, Sessions: rows}
}

func trimLastRune(value string) string {
	if value == "" {
		return value
	}
	_, width := utf8.DecodeLastRuneInString(value)
	return value[:len(value)-width]
}

// Identity fields and all four rows survive budgeting. Only display text can
// shrink, and any shortened command retains the explicit truncated indication.
func fitDisplay(snap *Snapshot) {
	fits := func() bool { b, _ := json.Marshal(snap); return len(b) <= MaxDisplayBytes }
	for !fits() && snap.Summary != "" {
		snap.Summary = trimLastRune(snap.Summary)
		snap.Truncated = true
	}
	for !fits() && snap.Project != "" {
		snap.Project = trimLastRune(snap.Project)
	}
	for !fits() && snap.Tool != "" {
		snap.Tool = trimLastRune(snap.Tool)
	}
	if snap.Catalog != nil {
		for i := range snap.Catalog.Sessions {
			for !fits() && snap.Catalog.Sessions[i].Project != "" {
				snap.Catalog.Sessions[i].Project = trimLastRune(snap.Catalog.Sessions[i].Project)
			}
		}
	}
}
