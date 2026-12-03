package beacon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHTTPApprovalAndAuthentication(t *testing.T) {
	s := &Server{Store: NewStore(time.Second, 0), Token: "a-long-test-token"}
	handler := s.Handler()
	remote := httptest.NewRequest(http.MethodGet, "/state", nil)
	remote.RemoteAddr = "192.0.2.4:1234"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, remote)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("remote without token = %d", w.Code)
	}
	remote.Header.Set("Authorization", "Bearer a-long-test-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, remote)
	if w.Code != http.StatusOK {
		t.Fatalf("remote with token = %d", w.Code)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	resp, err := http.Post(server.URL+"/hook", "application/json", strings.NewReader(
		`{"agent":"copilot","event":"permissionRequest","session_id":"s","tool":"bash","summary":"git status"}`))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	waited := make(chan string, 1)
	go func() {
		res, waitErr := http.Get(server.URL + "/wait-decision?id=" + created.ID)
		if waitErr != nil {
			waited <- waitErr.Error()
			return
		}
		defer res.Body.Close()
		var value struct {
			Decision string `json:"decision"`
		}
		_ = json.NewDecoder(res.Body).Decode(&value)
		waited <- value.Decision
	}()
	resp, err = http.Post(server.URL+"/decision", "application/json", strings.NewReader(`{"decision":"allow"}`))
	if err != nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("missing-ID response: %v, %v", resp, err)
	}
	resp.Body.Close()
	resp, err = http.Post(server.URL+"/decision", "application/json", strings.NewReader(`{"id":"`+created.ID+`","decision":"allow"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("decision response: %v, %v", resp, err)
	}
	resp.Body.Close()
	if got := <-waited; got != "allow" {
		t.Fatalf("wait decision = %q", got)
	}
	resp, err = http.Post(server.URL+"/decision", "application/json", strings.NewReader(`{"decision":"allow"}`))
	if err != nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate response: %v, %v", resp, err)
	}
	resp.Body.Close()
}

func TestLargeStateResponseDeclaresLengthWithoutChunking(t *testing.T) {
	store := NewStore(0, 0)
	for i := 0; i < DisplayPageSize; i++ {
		apply(t, store, HookEvent{
			Agent: "codex", Event: "PermissionRequest",
			SessionID: strings.Repeat("s", 120) + fmt.Sprintf("-%d", i),
			Project:   strings.Repeat("<", 20), Tool: strings.Repeat("<", 24),
			Summary: strings.Repeat("&", 96),
		})
	}
	server := httptest.NewServer((&Server{Store: store}).Handler())
	defer server.Close()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/state?view=sessions&query=7", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Close = true // Match the badge's Connection: close request.
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= 2048 || len(body) > 4096 {
		t.Fatalf("fixture must exceed automatic buffering and fit the badge: %d bytes", len(body))
	}
	declared, err := strconv.Atoi(response.Header.Get("Content-Length"))
	if err != nil || declared != len(body) || response.ContentLength != int64(len(body)) {
		t.Fatalf("declared length %q (%d) does not match %d-byte body", response.Header.Get("Content-Length"), response.ContentLength, len(body))
	}
	if response.StatusCode != http.StatusOK || len(response.TransferEncoding) != 0 || response.Header.Get("Transfer-Encoding") != "" {
		t.Fatalf("state response uses unsupported transport encoding: status %d, encoding %v", response.StatusCode, response.TransferEncoding)
	}
	var state Snapshot
	if err := json.Unmarshal(body, &state); err != nil || state.Query != 7 || len(state.Catalog.Sessions) != DisplayPageSize {
		t.Fatalf("catalog response: %v", err)
	}
}

func TestRemoteBadgeEndpointsRequireToken(t *testing.T) {
	tests := []struct {
		method, path, body string
		authorizedStatus   int
	}{
		{http.MethodGet, "/state", "", http.StatusOK},
		{http.MethodGet, "/health", "", http.StatusOK},
		{http.MethodPost, "/seen", `{"state":"idle"}`, http.StatusOK},
		{http.MethodPost, "/decision", `{"id":"missing","decision":"allow"}`, http.StatusConflict},
	}
	handler := (&Server{Store: NewStore(time.Second, 0), Token: "a-long-test-token"}).Handler()
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			for _, authorized := range []bool{false, true} {
				req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
				req.RemoteAddr = "192.0.2.4:1234"
				req.Header.Set("Content-Type", "application/json")
				if authorized {
					req.Header.Set("Authorization", "Bearer a-long-test-token")
				}
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, req)
				want := http.StatusUnauthorized
				if authorized {
					want = tt.authorizedStatus
				}
				if recorder.Code != want {
					t.Fatalf("authorized=%v: HTTP %d, want %d", authorized, recorder.Code, want)
				}
			}
		})
	}
}

func TestSerialProtocolUsesSameRequestID(t *testing.T) {
	store := NewStore(time.Second, 0)
	id, _ := store.Apply(HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "serial"})
	input := strings.NewReader("@beacon {\"type\":\"poll\"}\n@beacon {\"type\":\"decision\",\"id\":\"" + id + "\",\"decision\":\"deny\"}\n")
	var output bytes.Buffer
	_ = serveSerialStream(input, &output, &Server{Store: store})
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"request_id":"`+id+`"`) || !strings.Contains(lines[1], `"ok":true`) {
		t.Fatalf("serial output = %s", output.String())
	}

	decision, err := store.Wait(context.Background(), id)
	if err != nil || decision != "deny" {
		t.Fatalf("serial decision = %q, %v", decision, err)
	}
}

func TestBrowserOriginCannotMakeLocalDecisions(t *testing.T) {
	store := NewStore(time.Second, 0)
	id, err := store.Apply(HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/decision",
		strings.NewReader(`{"id":"`+id+`","decision":"allow"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.test")
	recorder := httptest.NewRecorder()
	(&Server{Store: store, Token: "token"}).Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden || store.Snapshot().State != NeedsApproval {
		t.Fatalf("browser decision: HTTP %d, state %s", recorder.Code, store.Snapshot().State)
	}
}

func TestHTTPAndUSBDisplaySelectorsAgreeAndEchoQuery(t *testing.T) {
	store := NewStore(0, 0)
	first := apply(t, store, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "first"})
	second := apply(t, store, HookEvent{Agent: "copilot", Event: "permissionRequest", SessionID: "second"})
	handler := (&Server{Store: store}).Handler()
	req := httptest.NewRequest(http.MethodGet, "/state?view=sessions&page=0&request_id="+second+"&query=42", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	var direct Snapshot
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &direct) != nil || direct.RequestID != second || direct.Query != 42 {
		t.Fatalf("HTTP selector: %d %s", response.Code, response.Body.String())
	}
	input := strings.NewReader(`@beacon {"type":"poll","view":"sessions","page":0,"request_id":"` + second + `","query":42}` + "\n")
	var output bytes.Buffer
	_ = serveSerialStream(input, &output, &Server{Store: store})
	var envelope struct {
		Type  string   `json:"type"`
		State Snapshot `json:"state"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(bytes.TrimSpace(output.Bytes()), []byte(serialPrefix)), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.State.RequestID != direct.RequestID || envelope.State.Query != direct.Query || envelope.State.Catalog.Total != direct.Catalog.Total {
		t.Fatal("USB and HTTP diverged")
	}
	if store.Snapshot().RequestID != first {
		t.Fatal("read-only selectors changed the queue head")
	}
	if err := store.Resolve(second, "allow"); err != nil {
		t.Fatal(err)
	}
	if store.Snapshot().RequestID != first {
		t.Fatal("decision crossed to head request")
	}
}

func TestDisplayQueriesRejectMalformedInput(t *testing.T) {
	handler := (&Server{Store: NewStore(0, 0)}).Handler()
	for _, query := range []string{"view=autopilot", "page=-1", "page=not-a-number", "query=-1", "query=2147483648", "request_id=" + strings.Repeat("x", 65), "request_id=bad%0Aid"} {
		req := httptest.NewRequest(http.MethodGet, "/state?"+query, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("accepted %s: %d", query, response.Code)
		}
	}
}

func TestHTTPWaitExpirationIsNotAnExplicitDenial(t *testing.T) {
	store := NewStore(0, 0)
	id := apply(t, store, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "expire"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/wait-decision?id="+id, nil).WithContext(ctx)
	req.RemoteAddr = "127.0.0.1:1234"
	response := httptest.NewRecorder()
	(&Server{Store: store}).Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"decision":"expired"`) || store.Snapshot().State != Expired {
		t.Fatalf("expiration: %d %s", response.Code, response.Body.String())
	}
}

func TestUSBMissingIDNeverResolvesHead(t *testing.T) {
	store := NewStore(0, 0)
	id := apply(t, store, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: "real"})
	var out bytes.Buffer
	_ = serveSerialStream(strings.NewReader("@beacon {\"type\":\"decision\",\"decision\":\"allow\"}\n"), &out, &Server{Store: store})
	if !strings.Contains(out.String(), `"ok":false`) || store.Snapshot().RequestID != id {
		t.Fatal("ID-less USB decision resolved a request")
	}
}

func TestDefaultUSBPollIncludesCatalogWithinFrameBudget(t *testing.T) {
	store := NewStore(0, 0)
	for i := 0; i < 8; i++ {
		apply(t, store, HookEvent{Agent: "codex", Event: "PermissionRequest", SessionID: strings.Repeat("x", 120) + fmt.Sprintf("-%03d", i), Project: strings.Repeat("<", 100), Tool: strings.Repeat("<", 100), Summary: strings.Repeat("<", 200)})
	}
	var out bytes.Buffer
	_ = serveSerialStream(strings.NewReader("@beacon {\"type\":\"poll\"}\n"), &out, &Server{Store: store})
	if out.Len() > 4096 || !strings.Contains(out.String(), `"catalog"`) {
		t.Fatalf("missing catalog or frame exceeds firmware budget: %d", out.Len())
	}
}
