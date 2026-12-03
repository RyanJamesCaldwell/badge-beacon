package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

func (m *manager) doctor(args []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(m.out)
	asJSON := flags.Bool("json", false, "print structured diagnostics")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected doctor argument")
	}
	var checks []check
	add := func(name string, ok bool, success, failure string) {
		if ok {
			checks = append(checks, check{name, "ok", success})
		} else {
			checks = append(checks, check{name, "error", failure})
		}
	}
	s, err := m.load()
	_, stateErr := os.Stat(filepath.Join(m.p.data, "settings.json"))
	add("installation", err == nil && stateErr == nil && s.Installed, "Installed settings found.", "Run scripts/setup from the source checkout.")
	if err != nil {
		s = settings{Port: 8787}
	}
	_, binErr := os.Stat(m.p.binary)
	add("command", binErr == nil, m.p.binary, "Installed executable is missing; rerun scripts/setup.")
	if !strings.Contains(":"+os.Getenv("PATH")+":", ":"+filepath.Dir(m.p.binary)+":") {
		checks = append(checks, check{"PATH", "warn", "Add " + filepath.Dir(m.p.binary) + " to PATH."})
	}
	token, tokenErr := os.ReadFile(filepath.Join(m.p.data, "token"))
	var config struct {
		Token string `json:"token"`
		Port  int    `json:"port"`
	}
	configData, configErr := os.ReadFile(filepath.Join(m.p.data, "pairing.json"))
	if configErr == nil {
		configErr = json.Unmarshal(configData, &config)
	}
	add("pairing", tokenErr == nil && configErr == nil && len(strings.TrimSpace(string(token))) >= 32 && config.Token == strings.TrimSpace(string(token)) && config.Port == s.Port, "Host pairing files agree.", "Pairing is missing or inconsistent; connect USB and run badge-beacon update.")
	if info, err := os.Stat(filepath.Join(m.p.data, "token")); err == nil {
		add("token permissions", info.Mode().Perm()&0077 == 0, "Private.", "Pairing token is readable by other users; rerun setup.")
	}
	names, serviceErr := m.ownedServices()
	info, _ := m.serviceInfo(label)
	pid := servicePID(info)
	add("login service", serviceErr == nil && contains(names, label) && pid > 0, "Managed by launchd; starts at login.", "Run badge-beacon service start; if that fails, rerun scripts/setup.")
	h, healthErr := readHealth(s.Port)
	daemonOK := healthErr == nil && pid > 0 && pid == h.PID
	add("daemon", daemonOK, fmt.Sprintf("Healthy on localhost:%d (PID %d).", s.Port, h.PID), "No healthy managed Badge Beacon listener; run badge-beacon service start or inspect the private daemon.log.")
	age := time.Since(h.Badge.SeenAt)
	add("badge", daemonOK && age >= -time.Second && age < 8*time.Second && contains([]string{"wifi", "usb"}, h.Badge.Transport), fmt.Sprintf("Connected over %s; last display report %.1fs ago.", h.Badge.Transport, age.Seconds()), "No recent badge report. Open agent beacon; check USB or the shared Wi-Fi network, then run badge-beacon update if the Mac address changed.")
	for _, agent := range s.Agents {
		version, versionErr := m.run(agent, "--version")
		add(agent+" CLI", versionErr == nil, strings.SplitN(strings.TrimSpace(string(version)), "\n", 2)[0], "Install "+agent+" or rerun setup --agents with your installed CLIs.")
		path := m.hookPath(s, agent)
		if path != m.currentHookPath(agent) {
			checks = append(checks, check{agent + " home", "warn", "Integration remains in " + filepath.Dir(path) + ". Run setup to move it to the current CLI home."})
		}
		data, readErr := os.ReadFile(path)
		merged, mergeErr := mergeHooks(data, agent, s.Hooks[agent], s.Hooks[agent])
		add(agent+" hooks", readErr == nil && mergeErr == nil && equalJSON(data, merged), "Global hooks registered; no clone-root requirement.", "Hooks are missing or changed; rerun badge-beacon setup.")
		if agent == "codex" {
			trusted, total, err := codexTrust(s.Hooks[agent], filepath.Dir(path))
			add("Codex trust", err == nil && total == len(events[agent]) && trusted == total, fmt.Sprintf("%d/%d Badge Beacon commands enabled and trusted.", trusted, total), fmt.Sprintf("%d/%d commands trusted. Open a new Codex session, run /hooks, and review/trust Badge Beacon.", trusted, len(events[agent])))
		}
	}
	if _, err := exec.LookPath("mpremote"); err != nil {
		checks = append(checks, check{"badge updates", "warn", "Install mpremote with pipx install mpremote before the next USB update."})
	}
	failures := 0
	for _, c := range checks {
		if c.Status == "error" {
			failures++
		}
	}
	if *asJSON {
		_ = json.NewEncoder(m.out).Encode(map[string]any{"ok": failures == 0, "checks": checks})
	} else {
		for _, c := range checks {
			fmt.Fprintf(m.out, "%-5s %-18s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
		}
	}
	if failures > 0 {
		return fmt.Errorf("%d checks need attention", failures)
	}
	return nil
}

// codexTrust uses native read-only discovery. It never creates a thread, calls a
// model, writes config.toml, or computes/persists a trust hash.
func codexTrust(expected map[string]json.RawMessage, home string) (int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--stdio")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "CODEX_HOME=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "CODEX_HOME="+home)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, 0, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, 0, err
	}
	defer func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	encoder, decoder := json.NewEncoder(in), json.NewDecoder(out)
	rpc := func(id int, method string, params any) (json.RawMessage, error) {
		if err := encoder.Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			return nil, err
		}
		for {
			var response struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if err := decoder.Decode(&response); err != nil {
				return nil, err
			}
			if string(response.ID) == strconv.Itoa(id) {
				if len(response.Error) > 0 {
					return nil, errors.New("Codex native hook discovery failed")
				}
				return response.Result, nil
			}
		}
	}
	if _, err := rpc(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "badge_beacon_doctor", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true}}); err != nil {
		return 0, 0, err
	}
	if err := encoder.Encode(map[string]any{"method": "initialized"}); err != nil {
		return 0, 0, err
	}
	data, err := rpc(2, "hooks/list", map[string]any{"cwds": []string{os.TempDir()}})
	if err != nil {
		return 0, 0, err
	}
	var result struct {
		Data []struct {
			Errors []json.RawMessage `json:"errors"`
			Hooks  []struct {
				Command string `json:"command"`
				Enabled bool   `json:"enabled"`
				Trust   string `json:"trustStatus"`
			} `json:"hooks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return 0, 0, err
	}
	commands := map[string]bool{}
	for _, raw := range expected {
		var h struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(raw, &h) == nil {
			commands[h.Command] = true
		}
	}
	trusted, total := 0, 0
	for _, group := range result.Data {
		if len(group.Errors) > 0 {
			return 0, 0, errors.New("Codex reported hook loading errors")
		}
		for _, h := range group.Hooks {
			if commands[h.Command] {
				total++
				if h.Enabled && h.Trust == "trusted" {
					trusted++
				}
			}
		}
	}
	return trusted, total, nil
}
