package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

const hookPresenceMaxAge = 20 * time.Second

func hookHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// A bridge redirect must not forward tool details or change a
			// decision's destination or request ID.
			return http.ErrUseLastResponse
		},
	}
}

func hookPassThrough(output io.Writer, reason string) error {
	// Hook stderr is surfaced by native CLIs. Normal disconnection stays quiet;
	// opt-in diagnostics contain only fixed codes, never payloads or URLs.
	if os.Getenv("BEACON_DEBUG") == "1" {
		log.Printf("Badge Beacon hook: %s; using native CLI handling", reason)
	}
	return json.NewEncoder(output).Encode(map[string]any{})
}

func hookBadgePresent(ctx context.Context, base string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return false
	}
	client := hookHTTPClient(500 * time.Millisecond)
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	var health struct {
		Product string `json:"product"`
		Badge   struct {
			Transport string    `json:"transport"`
			SeenAt    time.Time `json:"seen_at"`
		} `json:"badge"`
	}
	if readResponse(response, &health) != nil || health.Product != "badge-beacon" {
		return false
	}
	age := time.Since(health.Badge.SeenAt)
	return age >= -time.Second && age < hookPresenceMaxAge &&
		(health.Badge.Transport == "wifi" || health.Badge.Transport == "usb")
}

func monitorHookBadge(ctx context.Context, base string, cancel context.CancelFunc) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !hookBadgePresent(ctx, base) {
				cancel()
				return
			}
		}
	}
}
