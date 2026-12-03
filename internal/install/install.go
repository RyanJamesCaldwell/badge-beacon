package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Run implements lifecycle commands. The transport remains in the CLI's main package.
func Run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected setup, update, doctor, uninstall, or service")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	m := manager{userPaths(home), command, out}
	if args[0] == "doctor" {
		return m.doctor(args[1:])
	}
	if runtime.GOOS != "darwin" {
		return errors.New("Badge Beacon service installation currently supports macOS only")
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	var result error
	switch args[0] {
	case "setup", "update":
		result = m.setup(args[0], args[1:])
	case "uninstall":
		result = m.uninstall(args[1:])
	case "service":
		result = m.service(args[1:])
	default:
		result = fmt.Errorf("unknown lifecycle command %q", args[0])
	}
	unlock()
	if ready, ok := result.(*updateReady); ok {
		defer os.RemoveAll(ready.stage)
		cmd := exec.Command(ready.binary, ready.args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, out
		return cmd.Run()
	}
	return result
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func (m *manager) setup(action string, args []string) (result error) {
	previous, err := m.load()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	flags.SetOutput(m.out)
	serial := flags.String("serial", "", "badge USB serial port (auto-detected)")
	host := flags.String("host", os.Getenv("BEACON_HOST"), "Mac LAN IPv4 override")
	port := flags.Int("http-port", previous.Port, "daemon HTTP port")
	agents := flags.String("agents", "", "codex,copilot; defaults to previously selected or installed CLIs; none disables hooks")
	source := flags.String("source", "", "source checkout to build newer host software (update only)")
	skip := flags.Bool("skip-badge", false, "configure the Mac without writing the badge")
	usbOnly := flags.Bool("usb-only", previous.USBOnly, "disable badge Wi-Fi and bind the bridge to loopback")
	fromBuild := flags.Bool("built-source-update", false, "internal: install a source update without rebuilding again")
	flags.Usage = func() {
		fmt.Fprintf(m.out, "Usage: badge-beacon %s [options]\n", action)
		public := flag.NewFlagSet(action, flag.ContinueOnError)
		public.SetOutput(m.out)
		flags.VisitAll(func(value *flag.Flag) {
			if value.Name == "built-source-update" {
				return
			}
			public.Var(value.Value, value.Name, value.Usage)
			public.Lookup(value.Name).DefValue = value.DefValue
		})
		public.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments; use --help")
	}
	if *port < 1 || *port > 65535 {
		return errors.New("--http-port must be between 1 and 65535")
	}
	if *fromBuild && (action != "update" || *source == "") {
		return errors.New("--built-source-update is reserved for source update handoff")
	}
	if action != "update" && *source != "" {
		return errors.New("--source is only supported by update")
	}
	if action == "update" && *source != "" && !*fromBuild {
		return m.buildUpdate(*source, args)
	}
	next := previous
	next.Installed = true
	next.Port = *port
	next.USBOnly = *usbOnly
	if *agents != "" {
		next.Agents = []string{}
		if *agents != "none" {
			for _, agent := range strings.Split(*agents, ",") {
				if _, ok := events[agent]; !ok {
					return fmt.Errorf("unknown agent %q; use codex,copilot or none", agent)
				}
				if !contains(next.Agents, agent) {
					next.Agents = append(next.Agents, agent)
				}
			}
		}
	} else if next.Agents == nil {
		for _, agent := range []string{"codex", "copilot"} {
			if _, err := exec.LookPath(agent); err == nil {
				next.Agents = append(next.Agents, agent)
			}
		}
		if next.Agents == nil {
			next.Agents = []string{}
		}
	}
	next.Hooks = map[string]map[string]json.RawMessage{}
	next.HookPaths = map[string]string{}
	for _, agent := range next.Agents {
		if _, err := exec.LookPath(agent); err != nil {
			return fmt.Errorf("%s is not installed; choose --agents for the CLIs you use", agent)
		}
		next.Hooks[agent] = declarations(m.p.binary, agent)
		path := m.currentHookPath(agent)
		if action == "update" && previous.HookPaths[agent] != "" {
			path = previous.HookPaths[agent]
		}
		next.HookPaths[agent] = path
	}
	if !*skip {
		if _, err := exec.LookPath("mpremote"); err != nil {
			return errors.New("mpremote is required to update the badge; install it with pipx install mpremote")
		}
		explicit := *serial
		if explicit == "" {
			explicit = os.Getenv("BADGE_PORT")
		}
		next.Serial, err = m.serialPort(explicit)
		if err != nil {
			return err
		}
	} else if *serial != "" {
		next.Serial = *serial
	}
	var config []byte
	token, err := m.pairingToken()
	if err != nil {
		return err
	}
	if !*skip {
		var hosts []string
		if !next.USBOnly {
			hosts, err = m.networkHosts(*host)
			if err != nil {
				return err
			}
		}
		config = pairingConfig(hosts, next.Port, token, next.USBOnly)
	} else {
		config, _ = os.ReadFile(filepath.Join(m.p.data, "pairing.json"))
		if next.Port != previous.Port && len(config) > 0 {
			return errors.New("changing HTTP port requires updating the badge; omit --skip-badge")
		}
		if next.USBOnly != previous.USBOnly && len(config) > 0 {
			return errors.New("changing USB-only mode requires updating the badge; omit --skip-badge")
		}
	}
	changes, err := m.hookPlan(previous, next)
	if err != nil {
		return err
	}
	services, err := m.ownedServices()
	if err != nil {
		return err
	}
	if !portFree(next.Port) && (len(services) == 0 || next.Port != previous.Port) {
		return fmt.Errorf("port %d belongs to an unmanaged listener; stop that daemon before setup", next.Port)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		return err
	}
	var saved []savedFile
	for _, path := range []string{m.p.binary, m.p.plist, filepath.Join(m.p.data, "token"), filepath.Join(m.p.data, "pairing.json"), filepath.Join(m.p.data, "settings.json")} {
		before, err := snapshot(path)
		if err != nil {
			return err
		}
		saved = append(saved, before)
	}
	if saved[0].exists && (!saved[4].exists || !previous.Installed) && !bytes.Equal(saved[0].data, binary) {
		return errors.New("the install destination already contains an unowned binary; move it before setup")
	}
	if saved[1].exists && !ownedPlist(saved[1].data, m.p.binary) {
		return errors.New("the launchd plist is not owned by Badge Beacon; refusing to overwrite it")
	}
	for _, file := range saved {
		if err := m.backup(file); err != nil {
			return err
		}
	}
	if !*skip {
		if err := m.ejectDisk(); err != nil {
			return err
		}
	}
	var stopped []string
	started := false
	defer func() {
		if result == nil {
			return
		}
		var recovery []error
		if started {
			recovery = append(recovery, m.stopServices([]string{label}))
		}
		for _, change := range changes {
			current, err := os.ReadFile(change.before.path)
			if err == nil && bytes.Equal(current, change.after) {
				recovery = append(recovery, change.before.restore())
			}
		}
		for i := len(saved) - 1; i >= 0; i-- {
			recovery = append(recovery, saved[i].restore())
		}
		recovery = append(recovery, m.restoreServices(stopped))
		if err := errors.Join(recovery...); err != nil {
			result = errors.Join(result, fmt.Errorf("host recovery needs attention: %w", err))
		}
		fmt.Fprintln(m.out, "Setup failed; previous host files were restored where possible. If badge deployment began, rerun setup after resolving the error.")
	}()
	for _, name := range services {
		if err := m.stopServices([]string{name}); err != nil {
			return err
		}
		stopped = append(stopped, name)
	}
	if err := waitPortFree(next.Port); err != nil {
		return err
	}
	if err := atomicWrite(m.p.binary, binary, 0755); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(m.p.data, "token"), token, 0600); err != nil {
		return err
	}
	if len(config) > 0 {
		if err := atomicWrite(filepath.Join(m.p.data, "pairing.json"), config, 0600); err != nil {
			return err
		}
	}
	if !*skip {
		fmt.Fprintln(m.out, "Updating agent beacon over USB…")
		if err := m.deploy(next.Serial, config, false); err != nil {
			return err
		}
	}
	if err := m.applyHooks(changes); err != nil {
		return err
	}
	state, _ := json.MarshalIndent(next, "", "  ")
	if err := atomicWrite(filepath.Join(m.p.data, "settings.json"), append(state, '\n'), 0600); err != nil {
		return err
	}
	if err := atomicWrite(m.p.plist, m.plist(next), 0600); err != nil {
		return err
	}
	// Precreate the private log: launchd must not create it with permissive modes.
	log, err := os.OpenFile(filepath.Join(m.p.data, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_ = log.Close()
	if err := m.startService(); err != nil {
		return err
	}
	started = true
	if _, err := m.waitHealth(next.Port, !*skip); err != nil {
		return err
	}
	fmt.Fprintf(m.out, "Badge Beacon is installed. The service starts at login and reconnects automatically.\nCommand: %s\n", m.p.binary)
	if !strings.Contains(":"+os.Getenv("PATH")+":", ":"+filepath.Dir(m.p.binary)+":") {
		fmt.Fprintf(m.out, "Add %s to PATH to use badge-beacon from any directory.\n", filepath.Dir(m.p.binary))
	}
	if contains(next.Agents, "codex") {
		fmt.Fprintln(m.out, "Codex: open a new session, run /hooks, and review/trust the Badge Beacon commands once. Existing trust settings were preserved.")
	}
	if contains(next.Agents, "copilot") {
		fmt.Fprintln(m.out, "Copilot: start a new session; /env lists the installed global hooks.")
	}
	return nil
}

func (m *manager) buildUpdate(source string, args []string) error {
	root, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "cmd", "badge-beacon", "main.go")); err != nil {
		return errors.New("--source must point to a Badge Beacon source checkout")
	}
	stage, err := os.MkdirTemp(m.p.data, "build-")
	if err != nil {
		return err
	}
	bin := filepath.Join(stage, "badge-beacon")
	cmd := exec.Command("go", "-C", root, "build", "-o", bin, "./cmd/badge-beacon")
	cmd.Stdout, cmd.Stderr = m.out, m.out
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(stage)
		return err
	}
	// Release the parent lifecycle lock before the freshly built binary takes it.
	// Keep update semantics (including recorded hook homes) in the child.
	return &updateReady{binary: bin, args: sourceUpdateArgs(args), stage: stage}
}

func sourceUpdateArgs(args []string) []string {
	return append([]string{"update", "--built-source-update"}, args...)
}

type updateReady struct {
	binary string
	args   []string
	stage  string
}

func (u *updateReady) Error() string { return "new build ready" }

type health struct {
	Product string `json:"product"`
	PID     int    `json:"pid"`
	Badge   struct {
		Transport string    `json:"transport"`
		State     string    `json:"state"`
		SeenAt    time.Time `json:"seen_at"`
	} `json:"badge"`
}

func readHealth(port int) (health, error) {
	var h health
	client := http.Client{Timeout: 2 * time.Second}
	r, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return h, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return h, fmt.Errorf("health HTTP %d", r.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(r.Body, 65536)).Decode(&h)
	if err == nil && h.Product != "badge-beacon" {
		err = errors.New("HTTP listener is not Badge Beacon")
	}
	return h, err
}

func (m *manager) waitHealth(port int, badgeRequired bool) (health, error) {
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		h, err := readHealth(port)
		if err == nil {
			info, loaded := m.serviceInfo(label)
			if !loaded || servicePID(info) == 0 || servicePID(info) != h.PID {
				err = errors.New("listener is not the managed service process")
			}
		}
		if err == nil && (!badgeRequired || (time.Since(h.Badge.SeenAt) < 8*time.Second && (h.Badge.Transport == "wifi" || h.Badge.Transport == "usb"))) {
			if h.Badge.Transport == "" {
				fmt.Fprintln(m.out, "Daemon healthy; badge not connected yet.")
			} else {
				fmt.Fprintf(m.out, "Daemon healthy; badge transport: %s\n", h.Badge.Transport)
			}
			return h, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return health{}, errors.New("daemon/badge did not become healthy; check badge-beacon doctor and the private daemon log")
}

func (m *manager) service(args []string) error {
	if len(args) != 1 || !contains([]string{"start", "stop", "status"}, args[0]) {
		return errors.New("usage: badge-beacon service start|stop|status")
	}
	s, err := m.load()
	if err != nil {
		return err
	}
	names, err := m.ownedServices()
	if err != nil {
		return err
	}
	loaded := contains(names, label)
	switch args[0] {
	case "status":
		fmt.Fprintf(m.out, "Service loaded: %t\n", loaded)
		if !loaded {
			return errors.New("run badge-beacon service start")
		}
	case "stop":
		if loaded {
			return m.stopServices([]string{label})
		}
		fmt.Fprintln(m.out, "Service already stopped.")
	case "start":
		if loaded {
			fmt.Fprintln(m.out, "Service already loaded.")
			return nil
		}
		if !portFree(s.Port) {
			return errors.New("daemon port is occupied; stop the unmanaged listener first")
		}
		if err := m.startService(); err != nil {
			return err
		}
		_, err = m.waitHealth(s.Port, false)
		return err
	}
	return nil
}

func (m *manager) uninstall(args []string) (result error) {
	flags := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	flags.SetOutput(m.out)
	device := flags.Bool("badge", false, "also remove the badge app and restore its stock menu")
	purge := flags.Bool("purge", false, "also delete local pairing, backups, and logs")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected uninstall argument")
	}
	previous, err := m.load()
	if err != nil {
		return err
	}
	names, err := m.ownedServices()
	if err != nil {
		return err
	}
	if !previous.Installed {
		if len(names) > 0 {
			return errors.New("service exists without an active installation; rerun setup before uninstalling")
		}
		if *device {
			return errors.New("run setup before removing the badge installation")
		}
		if *purge {
			if err := os.RemoveAll(m.p.data); err != nil {
				return err
			}
		}
		fmt.Fprintln(m.out, "Badge Beacon is not installed. No hooks or executable were removed.")
		return nil
	}
	next := previous
	next.Installed = false
	next.Agents = []string{}
	next.Hooks = map[string]map[string]json.RawMessage{}
	next.HookPaths = map[string]string{}
	changes, err := m.hookPlan(previous, next)
	if err != nil {
		return err
	}
	var saved []savedFile
	for _, path := range []string{m.p.binary, m.p.plist, filepath.Join(m.p.data, "settings.json"), filepath.Join(m.p.data, "token"), filepath.Join(m.p.data, "pairing.json")} {
		before, err := snapshot(path)
		if err != nil {
			return err
		}
		saved = append(saved, before)
	}
	if saved[1].exists && !ownedPlist(saved[1].data, m.p.binary) {
		return errors.New("the launchd plist is not owned by Badge Beacon; refusing to remove it")
	}
	for _, file := range saved {
		if err := m.backup(file); err != nil {
			return err
		}
	}
	var serial string
	if *device {
		serial, err = m.serialPort("")
		if err != nil {
			return err
		}
		if err = m.ejectDisk(); err != nil {
			return err
		}
	}
	var stopped []string
	defer func() {
		if result == nil {
			return
		}
		var recovery []error
		for _, change := range changes {
			current, err := os.ReadFile(change.before.path)
			if err == nil && bytes.Equal(current, change.after) {
				recovery = append(recovery, change.before.restore())
			}
		}
		for i := len(saved) - 1; i >= 0; i-- {
			recovery = append(recovery, saved[i].restore())
		}
		recovery = append(recovery, m.restoreServices(stopped))
		if err := errors.Join(recovery...); err != nil {
			result = errors.Join(result, fmt.Errorf("host recovery needs attention: %w", err))
		}
		fmt.Fprintln(m.out, "Uninstall failed; previous host files were restored where possible. If badge removal began, its menu may already have been restored.")
	}()
	for _, name := range names {
		if err := m.stopServices([]string{name}); err != nil {
			return err
		}
		stopped = append(stopped, name)
	}
	if *device {
		if err := m.deploy(serial, nil, true); err != nil {
			return err
		}
	}
	if err := m.applyHooks(changes); err != nil {
		return err
	}
	for _, path := range []string{m.p.plist, m.p.binary} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	state, _ := json.MarshalIndent(next, "", "  ")
	if err := atomicWrite(filepath.Join(m.p.data, "settings.json"), state, 0600); err != nil {
		return err
	}
	if *purge {
		if err := os.RemoveAll(m.p.data); err != nil {
			return err
		}
	}
	fmt.Fprintln(m.out, "Badge Beacon hooks and login service removed. Unrelated hooks and Codex trust settings were preserved.")
	if !*purge {
		fmt.Fprintln(m.out, "Pairing, backups, and logs retained. Use uninstall --purge to remove them too.")
	}
	if !*device {
		fmt.Fprintln(m.out, "The badge app remains installed; it will show offline without a daemon.")
	}
	return nil
}
