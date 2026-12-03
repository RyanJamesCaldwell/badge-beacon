package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ryanjamescaldwell/badge-beacon/internal/beacon"
	"github.com/ryanjamescaldwell/badge-beacon/internal/install"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "setup", "update", "doctor", "uninstall", "service":
		err = install.Run(os.Args[1:], os.Stdout)
	case "help", "--help", "-h":
		usage()
		return
	case "serve":
		err = serve(os.Args[2:])
	case "hook":
		err = hook(os.Args[2:], os.Stdin, os.Stdout)
	case "sessions":
		err = listSessions(os.Args[2:], os.Stdout)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Print(err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Badge Beacon — agent status and approvals on your badge

Usage: badge-beacon COMMAND [OPTIONS]

  setup       Pair/update the badge, register hooks, and start the login service
  update      Redeploy embedded firmware; --source PATH builds newer source
  doctor      Check service, badge, hooks, and native Codex trust (--json)
  sessions    List visible sessions and pending approvals (--json)
  uninstall   Remove Mac integration (--badge also restores the stock menu)
  service     start | stop | status
  serve       Run the bridge directly (normally managed by launchd)
  hook        Internal CLI hook handler

Use badge-beacon COMMAND --help for setup/update/uninstall options.`)
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", ":8787", "HTTP listen address")
	serial := flags.String("serial", "", "optional badge USB serial port")
	tokenFile := flags.String("token-file", install.TokenFile(), "shared badge token file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	token, err := os.ReadFile(*tokenFile)
	if err != nil {
		return fmt.Errorf("read badge token (run badge-beacon setup first): %w", err)
	}
	if len(strings.TrimSpace(string(token))) < 32 {
		return errors.New("badge token must contain at least 32 characters")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store := beacon.NewStore(280*time.Second, 1300*time.Millisecond)
	server := &beacon.Server{Store: store, Token: strings.TrimSpace(string(token))}
	httpServer := &http.Server{
		Addr: *listen, Handler: server.Handler(),
		ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 * 1024,
	}
	if *serial != "" {
		go server.ServeSerial(ctx, *serial)
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdown); err != nil {
			log.Printf("HTTP shutdown: %v", err)
		}
	}()
	log.Printf("Badge Beacon listening on %s", *listen)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func hook(args []string, input io.Reader, output io.Writer) error {
	if len(args) != 2 || (args[0] != "copilot" && args[0] != "codex") {
		return errors.New("hook requires AGENT and EVENT")
	}
	agent, event := args[0], args[1]
	approval := agent == "copilot" && (event == "permissionRequest" || event == "PermissionRequest") ||
		agent == "codex" && event == "PermissionRequest"
	data, err := io.ReadAll(io.LimitReader(input, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 {
		return hookPassThrough(output, "input_unavailable")
	}
	e, err := beacon.ParseHook(agent, event, data)
	if err != nil {
		return hookPassThrough(output, "input_invalid")
	}
	recordDemoSession(e)
	if mode := beacon.NativeMode(agent, e.SessionID, data); mode != "" {
		e.Mode = mode
	}
	if agent == "copilot" && approval && e.Mode == "unattended" {
		// Copilot's permissionRequest hook precedes native policy and also runs
		// for allow-all. Observe it without adding a badge gate to that session.
		approval = false
		e.Event = "preToolUse"
	}
	return sendHook(agent, approval, e, output)
}

func sendHook(agent string, approval bool, e beacon.HookEvent, output io.Writer) error {
	base := os.Getenv("BEACON_URL")
	if base == "" {
		base = install.URL()
	}
	base = strings.TrimRight(base, "/")
	seconds := 270
	if approval {
		if value := os.Getenv("BEACON_WAIT_SECONDS"); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 275 {
				return hookPassThrough(output, "wait_configuration_invalid")
			}
			seconds = n
		}
		// An unavailable badge must not add an approval gate to the native CLI.
		if !hookBadgePresent(context.Background(), base) {
			return hookPassThrough(output, "badge_unavailable")
		}
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return hookPassThrough(output, "event_invalid")
	}
	client := hookHTTPClient(2 * time.Second)
	response, err := client.Post(base+"/hook", "application/json", bytes.NewReader(payload))
	if err != nil {
		return hookPassThrough(output, "bridge_unavailable")
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := readResponse(response, &result); err != nil {
		return hookPassThrough(output, "bridge_response_invalid")
	}
	if !approval {
		return json.NewEncoder(output).Encode(map[string]any{})
	}
	if result.ID == "" {
		return hookPassThrough(output, "request_id_missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		monitorHookBadge(ctx, base, cancel)
	}()
	defer func() { cancel(); <-monitorDone }()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/wait-decision?id="+url.QueryEscape(result.ID), nil)
	if err != nil {
		return hookPassThrough(output, "wait_configuration_invalid")
	}
	// There is one decision request. Cancellation tells the store to expire it;
	// retrying either endpoint could create duplicate gates or reuse a decision.
	response, err = hookHTTPClient(0).Do(request)
	if err != nil {
		return hookPassThrough(output, "approval_unavailable")
	}
	var decision struct {
		Decision string `json:"decision"`
	}
	if err := readResponse(response, &decision); err != nil {
		return hookPassThrough(output, "approval_response_invalid")
	}
	if decision.Decision != "allow" && decision.Decision != "deny" {
		return hookPassThrough(output, "approval_unavailable")
	}
	return json.NewEncoder(output).Encode(hookDecision(agent, e.Event, decision.Decision, "Denied on the badge"))
}

func hookDecision(agent, event, decision, reason string) any {
	if agent == "copilot" && (event == "permissionRequest" || event == "PermissionRequest") {
		out := map[string]any{"behavior": decision}
		if decision == "deny" {
			out["message"] = reason
		}
		return out
	}
	return beacon.HookDecision(agent, decision, reason)
}

func readResponse(response *http.Response, target any) error {
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 64*1024+1))
	if err != nil {
		return err
	}
	if len(data) > 64*1024 {
		return errors.New("response exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("expected one JSON response")
	}
	return nil
}
