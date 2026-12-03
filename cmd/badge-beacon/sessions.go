package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ryanjamescaldwell/badge-beacon/internal/install"
)

func listSessions(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sessions", flag.ContinueOnError)
	flags.SetOutput(out)
	asJSON := flags.Bool("json", false, "print all visible session pages as JSON")
	approvals := flags.Bool("approvals", false, "show only sessions waiting for a badge decision")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected sessions argument")
	}
	base := strings.TrimRight(os.Getenv("BEACON_URL"), "/")
	if base == "" {
		base = install.URL()
	}
	view := "sessions"
	if *approvals {
		view = "approvals"
	}
	client := http.Client{Timeout: 3 * time.Second}
	seen := map[string]bool{}
	var result map[string]any
	var items []any
	for page := 0; page < 64; page++ {
		r, err := client.Get(base + "/state?view=" + view + "&page=" + strconv.Itoa(page))
		if err != nil {
			return fmt.Errorf("cannot reach Badge Beacon; run badge-beacon doctor: %w", err)
		}
		var snapshot struct {
			Catalog json.RawMessage `json:"catalog"`
		}
		if err := readResponse(r, &snapshot); err != nil {
			return err
		}
		if len(snapshot.Catalog) == 0 {
			return errors.New("daemon does not support session browsing; update Badge Beacon")
		}
		var catalog map[string]any
		if err := json.Unmarshal(snapshot.Catalog, &catalog); err != nil {
			return err
		}
		if catalog == nil {
			return errors.New("daemon returned an invalid session catalog")
		}
		if page == 0 {
			result = catalog
		}
		rows, _ := catalog["sessions"].([]any)
		for _, row := range rows {
			item, ok := row.(map[string]any)
			if !ok {
				continue
			}
			key, _ := item["key"].(string)
			if key != "" && !seen[key] {
				seen[key] = true
				items = append(items, item)
			}
		}
		totalPages, _ := catalog["pages"].(float64)
		if totalPages < 1 || totalPages > 64 {
			return errors.New("daemon returned an invalid session page count")
		}
		if page+1 >= int(totalPages) {
			break
		}
	}
	if items == nil {
		items = []any{}
	}
	result["sessions"], result["page"], result["pages"], result["total"] = items, 0, 1, len(items)
	if *asJSON {
		return json.NewEncoder(out).Encode(result)
	}
	if len(items) == 0 {
		fmt.Fprintln(out, "No visible sessions. Unattended sessions are hidden unless they have a pending request.")
		return nil
	}
	for _, agent := range []string{"codex", "copilot"} {
		name := "OpenAI Codex"
		if agent == "copilot" {
			name = "GitHub Copilot"
		}
		var rows []map[string]any
		for _, row := range items {
			item := row.(map[string]any)
			if item["agent"] == agent {
				rows = append(rows, item)
			}
		}
		if len(rows) == 0 {
			continue
		}
		pending := 0
		for _, row := range rows {
			count, _ := row["pending"].(float64)
			pending += int(count)
		}
		fmt.Fprintf(out, "%s: %d sessions, %d pending approvals\n", name, len(rows), pending)
		for _, row := range rows {
			state, _ := row["state"].(string)
			if row["stale"] == true {
				state = "stale"
			}
			project, _ := row["project"].(string)
			label, _ := row["label"].(string)
			mode, _ := row["mode"].(string)
			fmt.Fprintf(out, "  %-24s %-8s %-16s %s\n", project, label, state, mode)
		}
	}
	return nil
}
