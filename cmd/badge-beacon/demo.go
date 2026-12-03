package main

import (
	"encoding/json"
	"os"

	"github.com/ryanjamescaldwell/badge-beacon/internal/beacon"
)

// The recording parent supplies a private, nonexistent file. Binding the
// observer to this CLI's SessionStart avoids guessing among concurrent sessions.
func recordDemoSession(e beacon.HookEvent) {
	if e.Event != "SessionStart" && e.Event != "sessionStart" {
		return
	}
	path := os.Getenv("BEACON_DEMO_SESSION_FILE")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_ = json.NewEncoder(f).Encode(map[string]string{"agent": e.Agent, "session_id": e.SessionID, "key": beacon.SessionKey(e.Agent, e.SessionID)})
}
