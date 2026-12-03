package beacon

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Presence struct {
	Transport string    `json:"transport,omitempty"`
	State     Status    `json:"state,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	SeenAt    time.Time `json:"seen_at"`
}

type Server struct {
	Store *Store
	Token string
	mu    sync.Mutex
	seen  Presence
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/state", s.state)
	mux.HandleFunc("/hook", s.hook)
	mux.HandleFunc("/decision", s.decision)
	mux.HandleFunc("/wait-decision", s.wait)
	mux.HandleFunc("/seen", s.recordSeen)
	mux.HandleFunc("/health", s.health)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		local := err == nil && ip != nil && ip.IsLoopback()
		header := r.Header.Get("Authorization")
		token := strings.TrimPrefix(header, "Bearer ")
		authorized := strings.HasPrefix(header, "Bearer ") && s.Token != "" &&
			subtle.ConstantTimeCompare([]byte(token), []byte(s.Token)) == 1
		if !local && !authorized {
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "browser origins are not accepted", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) markSeen(transport string, state Status, id string) error {
	if len(id) > 64 || id != "" && !validSessionID(id) {
		return errors.New("invalid displayed request id")
	}
	switch state {
	case Idle, Working, NeedsApproval, Approved, Denied, Expired, Done, Failed:
	default:
		return errors.New("invalid displayed state")
	}
	s.mu.Lock()
	s.seen = Presence{Transport: transport, State: state, RequestID: id, SeenAt: time.Now().UTC()}
	s.mu.Unlock()
	return nil
}

func (s *Server) recordSeen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var report struct {
		State     Status `json:"state"`
		RequestID string `json:"request_id"`
	}
	if err := decodeJSON(r, &report); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.markSeen("wifi", report.State, report.RequestID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "recorded"})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	s.mu.Lock()
	seen := s.seen
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "product": "badge-beacon", "pid": os.Getpid(), "badge": seen})
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	q := DisplayQuery{View: r.URL.Query().Get("view"), RequestID: r.URL.Query().Get("request_id")}
	for name, target := range map[string]*int{"page": &q.Page, "query": &q.Query} {
		if value := r.URL.Query().Get(name); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil {
				http.Error(w, "invalid display query", http.StatusBadRequest)
				return
			}
			*target = n
		}
	}
	if !validDisplayQuery(q) {
		http.Error(w, "invalid display query", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, s.Store.Display(q))
}

func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var e HookEvent
	if err := decodeJSON(r, &e); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id, err := s.Store.Apply(e)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (s *Server) decision(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var req struct {
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	if err := decodeJSON(r, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.Store.Resolve(req.ID, req.Decision); err != nil {
		code := http.StatusConflict
		if errors.Is(err, ErrInvalidDecision) {
			code = http.StatusBadRequest
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "recorded"})
}

func (s *Server) wait(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id is required", http.StatusBadRequest)
		return
	}
	decision, err := s.Store.Wait(r.Context(), id)
	if err != nil {
		if errors.Is(err, ErrExpired) {
			writeJSON(w, http.StatusOK, map[string]string{"decision": "expired"})
			return
		}
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"decision": decision})
}

func decodeJSON(r *http.Request, target any) error {
	defer r.Body.Close()
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		return errors.New("Content-Type must be application/json")
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 64*1024))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("expected a single JSON object")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		http.Error(w, "could not encode response", http.StatusInternalServerError)
		return
	}
	data = append(data, '\n')
	w.Header().Set("Content-Type", "application/json")
	// The badge's small HTTP client requires a declared length. Streaming a
	// catalog larger than net/http's automatic buffer otherwise uses chunking.
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func methodNotAllowed(w http.ResponseWriter) {
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}
