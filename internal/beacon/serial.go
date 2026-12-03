package beacon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

const serialPrefix = "@beacon "

type serialMessage struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	Decision  string `json:"decision,omitempty"`
	State     Status `json:"state,omitempty"`
	View      string `json:"view,omitempty"`
	Page      int    `json:"page,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	Query     int    `json:"query,omitempty"`
}

// ServeSerial reconnects after unplugging; the USB protocol carries the same
// snapshots and request IDs as HTTP. The serial port is opt-in.
func (s *Server) ServeSerial(ctx context.Context, path string) {
	for ctx.Err() == nil {
		if err := serialOnce(ctx, path, s); err != nil && ctx.Err() == nil {
			log.Printf("serial %s: %v; retrying", path, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func serialOnce(ctx context.Context, path string, server *Server) error {
	if output, err := exec.CommandContext(ctx, "stty", "-f", path, "115200", "raw", "-echo").CombinedOutput(); err != nil {
		return fmt.Errorf("configure port: %w: %s", err, strings.TrimSpace(string(output)))
	}
	port, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer port.Close()
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = port.Close()
		case <-stop:
		}
	}()
	defer close(stop)
	log.Printf("serial connected: %s", path)
	return serveSerialStream(port, port, server)
}

func serveSerialStream(input io.Reader, output io.Writer, server *Server) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 1024), 16*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, serialPrefix) {
			continue
		}
		var msg serialMessage
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, serialPrefix)), &msg); err != nil {
			log.Printf("invalid serial message: %v", err)
			continue
		}
		switch msg.Type {
		case "poll":
			q := DisplayQuery{View: msg.View, Page: msg.Page, RequestID: msg.RequestID, Query: msg.Query}
			if !validDisplayQuery(q) {
				if err := serialWrite(output, map[string]any{"type": "error", "error": "invalid display query"}); err != nil {
					return err
				}
				continue
			}
			snapshot := server.Store.Display(q)
			if err := serialWrite(output, map[string]any{"type": "state", "state": snapshot}); err != nil {
				return err
			}
		case "decision":
			err := server.Store.Resolve(msg.ID, msg.Decision)
			response := map[string]any{"type": "ack", "id": msg.ID, "ok": err == nil}
			if err != nil {
				response["error"] = err.Error()
			}
			if err := serialWrite(output, response); err != nil {
				return err
			}
		case "seen":
			if err := server.markSeen("usb", msg.State, msg.ID); err != nil {
				log.Printf("invalid serial display report: %v", err)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}

func serialWrite(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data)+len(serialPrefix)+1 > 4096 {
		return fmt.Errorf("serial frame exceeds 4096 bytes")
	}
	_, err = fmt.Fprintf(w, "%s%s\n", serialPrefix, data)
	return err
}
