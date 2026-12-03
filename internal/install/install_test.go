package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	m          manager
	s          settings
	loaded     bool
	server     *http.Server
	listener   net.Listener
	calls      []string
	failDeploy bool
	failStarts int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("CODEX_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	home := t.TempDir()
	p := userPaths(home)
	f := &fixture{m: manager{p: p, out: io.Discard}, loaded: true}
	f.m.run = f.run
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	f.s = settings{Schema: 1, Installed: true, Port: port, Serial: "/dev/cu.test", Agents: []string{}, Hooks: map[string]map[string]json.RawMessage{}}
	state, _ := json.Marshal(f.s)
	for path, data := range map[string][]byte{
		filepath.Join(p.data, "settings.json"): state,
		filepath.Join(p.data, "token"):         []byte(strings.Repeat("a", 48) + "\n"),
		filepath.Join(p.data, "pairing.json"):  pairingConfig([]string{"test.local", "198.51.100.20"}, port, []byte(strings.Repeat("a", 48))),
		p.binary:                               []byte("old executable"), p.plist: f.m.plist(f.s),
		p.codex: []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"other","timeout":5}]}]},"preserve":true}`),
	} {
		if err := atomicWrite(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	tools := filepath.Join(home, "tools")
	for _, name := range []string{"codex", "copilot", "mpremote"} {
		if err := atomicWrite(filepath.Join(tools, name), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	t.Cleanup(func() {
		if f.server != nil {
			_ = f.server.Close()
		}
	})
	return f
}

func (f *fixture) run(name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "launchctl":
		switch args[0] {
		case "list":
			if args[1] == label && f.loaded {
				return []byte("{\n\t\"PID\" = 123;\n\t\"Program\" = " + strconv.Quote(f.m.p.binary) + ";\n}"), nil
			}
			return nil, errors.New("not loaded")
		case "bootout":
			f.loaded = false
			if f.server != nil {
				_ = f.server.Close()
				f.server = nil
			}
			return nil, nil
		case "bootstrap":
			if f.failStarts > 0 {
				f.failStarts--
				return nil, errors.New("simulated launchd failure")
			}
			var err error
			f.listener, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", f.s.Port))
			if err != nil {
				return nil, err
			}
			f.server = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"product": "badge-beacon", "pid": 123, "badge": map[string]any{"transport": "wifi", "state": "idle", "seen_at": time.Now().UTC()}})
			})}
			go f.server.Serve(f.listener)
			f.loaded = true
			return nil, nil
		}
	case "mpremote":
		if len(args) == 1 && args[0] == "devs" {
			return []byte("/dev/cu.test test 2e8a:0005 Pimoroni GitHub Badger MicroPython\n"), nil
		}
		if f.failDeploy {
			return nil, errors.New("simulated USB failure")
		}
		return []byte("badge updated\n"), nil
	case "scutil":
		return []byte("Test-Mac\n"), nil
	case "route":
		return []byte("interface: en0\n"), nil
	case "ipconfig":
		return []byte("198.51.100.20\n"), nil
	case "mount":
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected command: %s %v", name, args)
}

func TestSetupIdempotentServiceAndSourceIndependentPayload(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 2; i++ {
		if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "none"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.m.setup("setup", []string{"--skip-badge"}); err != nil {
		t.Fatal(err)
	}
	s, err := f.m.load()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Agents) != 0 || s.Agents == nil || !f.loaded {
		t.Fatal("disabled hooks or service state did not survive repeated setup")
	}
	if token, _ := os.ReadFile(filepath.Join(f.m.p.data, "token")); string(token) != strings.Repeat("a", 48)+"\n" {
		t.Fatal("pairing rotated")
	}
	assets := t.TempDir()
	if err := extractAssets(assets); err != nil {
		t.Fatal(err)
	}
	app, err := os.ReadFile(filepath.Join(assets, "beacon", "__init__.py"))
	if err != nil || !bytes.Contains(app, []byte("AGENT / BEACON")) {
		t.Fatal("installed payload requires source tree")
	}
	if err := f.m.uninstall(nil); err != nil {
		t.Fatal(err)
	}
	if f.loaded {
		t.Fatal("uninstall left service running")
	}
	for _, path := range []string{f.m.p.binary, f.m.p.plist} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("uninstall left host executable or plist")
		}
	}
	if _, err := os.Stat(filepath.Join(f.m.p.data, "token")); err != nil {
		t.Fatal("uninstall discarded pairing")
	}
	other, _ := os.ReadFile(f.m.p.codex)
	if !bytes.Contains(other, []byte("other")) {
		t.Fatal("uninstall removed unrelated hooks")
	}
}

func TestSetupLeavesUnselectedCLIHookSymlinksUntouched(t *testing.T) {
	for _, selected := range []string{"codex", "copilot", "none"} {
		t.Run(selected, func(t *testing.T) {
			f := newFixture(t)
			unselected := f.m.p.codex
			if selected == "codex" {
				unselected = f.m.p.copilot
			}
			if err := os.MkdirAll(filepath.Dir(unselected), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(unselected); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "user-hooks.json")
			original := []byte(`{"hooks":{},"note":"managed elsewhere"}`)
			if err := os.WriteFile(target, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, unselected); err != nil {
				t.Fatal(err)
			}
			if err := f.m.setup("setup", []string{"--skip-badge", "--agents", selected}); err != nil {
				t.Fatal(err)
			}
			if err := f.m.uninstall(nil); err != nil {
				t.Fatal(err)
			}
			if link, err := os.Readlink(unselected); err != nil || link != target {
				t.Fatalf("unselected hook symlink changed: %q, %v", link, err)
			}
			if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, original) {
				t.Fatalf("unselected hook contents changed: %v", err)
			}
		})
	}
}

func TestUninstallLeavesNewUnmanagedHookHomeUntouched(t *testing.T) {
	f := newFixture(t)
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "codex"}); err != nil {
		t.Fatal(err)
	}
	oldPath := f.m.p.codex
	target := filepath.Join(t.TempDir(), "hooks.json")
	original := []byte(`{"hooks":{},"note":"another home"}`)
	if err := os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}
	f.m.p.codex = filepath.Join(t.TempDir(), "hooks.json")
	if err := os.Symlink(target, f.m.p.codex); err != nil {
		t.Fatal(err)
	}
	if err := f.m.uninstall(nil); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(f.m.p.codex); err != nil || link != target {
		t.Fatal("new CLI home symlink changed")
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, original) {
		t.Fatal("new CLI home contents changed")
	}
	if data, err := os.ReadFile(oldPath); err != nil || bytes.Contains(data, []byte(" hook codex ")) {
		t.Fatal("owned declarations remain in recorded CLI home")
	}
}

func TestSetupRollsBackHooksBinaryAndServiceAfterStartFailure(t *testing.T) {
	f := newFixture(t)
	paths := []string{f.m.p.binary, f.m.p.plist, f.m.p.codex, filepath.Join(f.m.p.data, "settings.json"), filepath.Join(f.m.p.data, "token"), filepath.Join(f.m.p.data, "pairing.json")}
	before := map[string][]byte{}
	for _, p := range paths {
		before[p], _ = os.ReadFile(p)
	}
	f.failStarts = 1
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "codex"}); err == nil {
		t.Fatal("expected launchd failure")
	}
	for p, b := range before {
		current, _ := os.ReadFile(p)
		if !bytes.Equal(current, b) {
			t.Fatalf("failed update did not restore %s", p)
		}
	}
	if !f.loaded {
		t.Fatal("previous service was not restarted")
	}
}

func TestBadgeFailureRestoresOnlyPreviouslyRunningService(t *testing.T) {
	for _, loaded := range []bool{true, false} {
		t.Run(strconv.FormatBool(loaded), func(t *testing.T) {
			f := newFixture(t)
			f.loaded = loaded
			f.failDeploy = true
			before, _ := os.ReadFile(f.m.p.binary)
			if err := f.m.setup("setup", []string{"--agents", "none"}); err == nil {
				t.Fatal("expected USB failure")
			}
			after, _ := os.ReadFile(f.m.p.binary)
			if !bytes.Equal(before, after) {
				t.Fatal("binary was not restored")
			}
			if f.loaded != loaded {
				t.Fatal("changed deliberate stopped/running service state")
			}
		})
	}
}

func TestUnmanagedListenerAndForeignServiceAreNotStopped(t *testing.T) {
	f := newFixture(t)
	f.loaded = false
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", f.s.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "none"}); err == nil {
		t.Fatal("accepted foreign listener")
	}
	for _, call := range f.calls {
		if strings.Contains(call, "bootout") || strings.Contains(call, "bootstrap") {
			t.Fatal("stopped or started service despite foreign listener")
		}
	}
	f.m.run = func(name string, args ...string) ([]byte, error) {
		if name == "launchctl" && args[0] == "list" && args[1] == label {
			return []byte(`{"Program" = "/unrelated/program";}`), nil
		}
		return nil, errors.New("absent")
	}
	if _, err := f.m.ownedServices(); err == nil {
		t.Fatal("accepted foreign launchd owner")
	}
}

func TestLockAndSymlinkProtection(t *testing.T) {
	f := newFixture(t)
	unlock, err := f.m.lock()
	if err != nil {
		t.Fatal(err)
	}
	if unlock2, err := f.m.lock(); err == nil {
		unlock2()
		t.Fatal("two lifecycle owners acquired the lock")
	}
	unlock()
	unlock, err = f.m.lock()
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("retain"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(link, []byte("overwrite"), 0600); err == nil {
		t.Fatal("followed a destination symlink")
	}
	data, _ := os.ReadFile(target)
	if string(data) != "retain" {
		t.Fatal("symlink target overwritten")
	}
}

func TestUninstallLeavesForeignExecutableAfterPriorUninstall(t *testing.T) {
	f := newFixture(t)
	f.loaded = false
	f.s.Installed = false
	state, _ := json.Marshal(f.s)
	if err := atomicWrite(filepath.Join(f.m.p.data, "settings.json"), state, 0600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(f.m.p.binary, []byte("foreign replacement"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := f.m.uninstall([]string{"--purge"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(f.m.p.binary)
	if string(data) != "foreign replacement" {
		t.Fatal("removed unowned executable")
	}
}

func TestUninstallFailurePreservesUserEditAndRestartsService(t *testing.T) {
	f := newFixture(t)
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "codex"}); err != nil {
		t.Fatal(err)
	}
	originalRun := f.m.run
	userEdit := []byte(`{"hooks":{},"user":"concurrent edit"}`)
	f.m.run = func(name string, args ...string) ([]byte, error) {
		data, err := originalRun(name, args...)
		if name == "launchctl" && args[0] == "bootout" {
			if e := atomicWrite(f.m.p.codex, userEdit, 0600); e != nil {
				return nil, e
			}
		}
		return data, err
	}
	if err := f.m.uninstall(nil); err == nil {
		t.Fatal("expected hook conflict")
	}
	data, _ := os.ReadFile(f.m.p.codex)
	if !bytes.Equal(data, userEdit) {
		t.Fatal("recovery overwrote concurrent user edit")
	}
	if !f.loaded {
		t.Fatal("previous service was not restarted")
	}
	s, err := f.m.load()
	if err != nil || !s.Installed {
		t.Fatal("failed uninstall discarded installation ownership")
	}
}

func TestLaunchdIdentityUsesExecutableNotLaterArguments(t *testing.T) {
	binary := "/tmp/Beacon with ' quotes"
	args := func(first string) []byte {
		return []byte("{\n\t\"ProgramArguments\" = (\n\t\t" + strconv.Quote(first) + ";\n\t\t" + strconv.Quote(binary) + ";\n\t);\n}")
	}
	if !hasProgram(args(binary), binary) {
		t.Fatal("did not recognize executable")
	}
	if hasProgram(args("/unrelated/launcher"), binary) {
		t.Fatal("treated later argument as executable ownership")
	}
	explicit := append([]byte("\"Program\" = \"/unrelated/launcher\";\n"), args(binary)...)
	if hasProgram(explicit, binary) {
		t.Fatal("ignored explicit Program ownership")
	}
}

func TestUnloadedPlistOwnershipChecksActualExecutable(t *testing.T) {
	f := newFixture(t)
	if !ownedPlist(f.m.plist(f.s), f.m.p.binary) {
		t.Fatal("did not recognize generated plist")
	}
	foreign := []byte(`<plist version="1.0"><dict><key>Label</key><string>` + label + `</string><key>ProgramArguments</key><array><string>/foreign/daemon</string><string>` + xmlText(f.m.p.binary) + `</string></array></dict></plist>`)
	if ownedPlist(foreign, f.m.p.binary) {
		t.Fatal("later argument proved ownership")
	}
	explicit := []byte(`<plist><dict><key>Label</key><string>` + label + `</string><key>Program</key><string>/foreign/daemon</string><key>ProgramArguments</key><array><string>` + xmlText(f.m.p.binary) + `</string></array></dict></plist>`)
	if ownedPlist(explicit, f.m.p.binary) {
		t.Fatal("ignored explicit Program")
	}
	f.loaded = false
	if err := atomicWrite(f.m.p.plist, foreign, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "none"}); err == nil {
		t.Fatal("setup overwrote foreign unloaded plist")
	}
	if err := f.m.uninstall(nil); err == nil {
		t.Fatal("uninstall removed foreign unloaded plist")
	}
	if err := f.m.service([]string{"start"}); err == nil {
		t.Fatal("service start launched a foreign unloaded plist")
	}
	for _, call := range f.calls {
		if strings.HasPrefix(call, "launchctl bootstrap") {
			t.Fatal("foreign plist reached launchctl")
		}
	}
	data, _ := os.ReadFile(f.m.p.plist)
	if !bytes.Equal(data, foreign) {
		t.Fatal("foreign plist changed")
	}
}

func TestSourceBuildHandoffPreservesRecordedHookHome(t *testing.T) {
	f := newFixture(t)
	defaultPath := f.m.p.codex
	customPath := filepath.Join(f.m.p.home, "custom codex", "hooks.json")
	f.m.p.codex = customPath
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "codex"}); err != nil {
		t.Fatal(err)
	}
	f.m.p.codex = defaultPath
	source := filepath.Join(f.m.p.home, "new source")
	if err := atomicWrite(filepath.Join(source, "cmd", "badge-beacon", "main.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Build succeeds without compiling unrelated code; exercise the actual
	// build-to-child handoff and then run the child's lifecycle arguments.
	tools := strings.Split(os.Getenv("PATH"), ":")[0]
	if err := atomicWrite(filepath.Join(tools, "go"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	err := f.m.setup("update", []string{"--source", source, "--skip-badge"})
	ready, ok := err.(*updateReady)
	if !ok {
		t.Fatalf("source update did not hand off: %v", err)
	}
	defer os.RemoveAll(ready.stage)
	if ready.args[0] != "update" {
		t.Fatal("source update became setup")
	}
	if err := f.m.setup(ready.args[0], ready.args[1:]); err != nil {
		t.Fatalf("child rebuilt or lost update semantics: %v", err)
	}
	s, err := f.m.load()
	if err != nil || s.HookPaths["codex"] != customPath {
		t.Fatal("source update moved registered hooks")
	}
	custom, _ := os.ReadFile(customPath)
	if !bytes.Contains(custom, []byte(" hook codex ")) {
		t.Fatal("source update unregistered old home")
	}
}

func TestUSBOnlySetupPersistsWithoutLANLookup(t *testing.T) {
	f := newFixture(t)
	originalRun := f.m.run
	f.m.run = func(name string, args ...string) ([]byte, error) {
		if name == "route" || name == "scutil" || name == "ipconfig" {
			return nil, errors.New("offline network must not be consulted")
		}
		return originalRun(name, args...)
	}
	if err := f.m.setup("setup", []string{"--agents", "none", "--usb-only"}); err != nil {
		t.Fatal(err)
	}
	s, err := f.m.load()
	if err != nil || !s.USBOnly {
		t.Fatal("USB-only mode was not stored")
	}
	data, _ := os.ReadFile(f.m.p.plist)
	if !bytes.Contains(data, []byte(fmt.Sprintf("127.0.0.1:%d", s.Port))) {
		t.Fatal("USB-only service exposed a LAN listener")
	}
	var config map[string]any
	data, _ = os.ReadFile(filepath.Join(f.m.p.data, "pairing.json"))
	_ = json.Unmarshal(data, &config)
	if config["wifi_enabled"] != false {
		t.Fatal("badge Wi-Fi was not disabled")
	}
	if err := f.m.setup("update", []string{"--agents", "none"}); err != nil {
		t.Fatal(err)
	}
	s, _ = f.m.load()
	if !s.USBOnly {
		t.Fatal("update silently enabled Wi-Fi")
	}
}

func TestRecordedHookHomesSurviveEnvironmentChangesAndMove(t *testing.T) {
	f := newFixture(t)
	defaultPath := f.m.p.codex
	customPath := filepath.Join(f.m.p.home, "custom codex", "hooks.json")
	f.m.p.codex = customPath
	if err := f.m.setup("setup", []string{"--skip-badge", "--agents", "codex"}); err != nil {
		t.Fatal(err)
	}
	s, err := f.m.load()
	if err != nil || s.HookPaths["codex"] != customPath {
		t.Fatal("custom destination was not recorded")
	}
	f.m.p.codex = defaultPath
	if err := f.m.setup("update", []string{"--skip-badge"}); err != nil {
		t.Fatal(err)
	}
	s, err = f.m.load()
	if err != nil || s.HookPaths["codex"] != customPath {
		t.Fatal("firmware update moved registered hooks")
	}
	if err := f.m.setup("setup", []string{"--skip-badge"}); err != nil {
		t.Fatal(err)
	}
	s, err = f.m.load()
	if err != nil || s.HookPaths["codex"] != defaultPath {
		t.Fatal("setup did not move to selected home")
	}
	custom, _ := os.ReadFile(customPath)
	if bytes.Contains(custom, []byte(" hook codex ")) {
		t.Fatal("old home retained owned handlers")
	}
	thirdPath := filepath.Join(f.m.p.home, "another codex", "hooks.json")
	other := []byte(`{"hooks":{},"unrelated":"preserve"}`)
	if err := atomicWrite(thirdPath, other, 0600); err != nil {
		t.Fatal(err)
	}
	f.m.p.codex = thirdPath
	if err := f.m.uninstall(nil); err != nil {
		t.Fatal(err)
	}
	registered, _ := os.ReadFile(defaultPath)
	if bytes.Contains(registered, []byte(" hook codex ")) {
		t.Fatal("uninstall stranded hooks in recorded home")
	}
	if !bytes.Contains(registered, []byte("other")) {
		t.Fatal("unrelated hook was removed")
	}
	current, _ := os.ReadFile(thirdPath)
	if !bytes.Equal(current, other) {
		t.Fatal("uninstall changed unrelated current CLI home")
	}
}
