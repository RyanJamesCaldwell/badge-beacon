package install

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/ryanjamescaldwell/badge-beacon/badge"
)

func (m *manager) serialPort(explicit string) (string, error) {
	b, err := m.run("mpremote", "devs")
	if err != nil {
		return "", err
	}
	var ports []string
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[2] == "2e8a:0005" && strings.Contains(line, "Badger") {
			ports = append(ports, fields[0])
		}
	}
	if explicit != "" {
		for _, port := range ports {
			if explicit == port {
				return port, nil
			}
		}
		return "", fmt.Errorf("%s is not a connected supported badge; reconnect USB or use --skip-badge", explicit)
	}
	if len(ports) != 1 {
		return "", fmt.Errorf("found %d supported badges; connect one badge or specify --serial", len(ports))
	}
	return ports[0], nil
}

func (m *manager) networkHosts(explicit string) ([]string, error) {
	name, err := m.run("scutil", "--get", "LocalHostName")
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(string(name)) + ".local"
	ip := explicit
	if ip == "" {
		route, err := m.run("route", "-n", "get", "default")
		if err != nil {
			return nil, errors.New("no default network route; connect to the badge's LAN or use --host LAN_IP")
		}
		var iface string
		for _, line := range strings.Split(string(route), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 && f[0] == "interface:" {
				iface = f[1]
			}
		}
		if iface == "" {
			return nil, errors.New("no network interface found; use --host LAN_IP")
		}
		address, err := m.run("ipconfig", "getifaddr", iface)
		if err != nil {
			return nil, errors.New("no LAN IPv4 found; use --host LAN_IP")
		}
		ip = strings.TrimSpace(string(address))
	}
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() == nil || parsed.IsLoopback() || parsed.IsMulticast() || parsed.IsUnspecified() {
		return nil, errors.New("--host must be a LAN IPv4 address")
	}
	return []string{host, ip}, nil
}

func (m *manager) pairingToken() ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(m.p.data, "token"))
	if err == nil {
		token := strings.TrimSpace(string(data))
		if len(token) < 32 {
			return nil, errors.New("invalid existing pairing token; refusing to rotate it silently")
		}
		for _, c := range token {
			if c < 33 || c > 126 {
				return nil, errors.New("invalid existing pairing token")
			}
		}
		return []byte(token + "\n"), nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	return []byte(hex.EncodeToString(token[:]) + "\n"), nil
}

func extractAssets(dir string) error {
	return fs.WalkDir(badge.Assets, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := badge.Assets.ReadFile(path)
		if err != nil {
			return err
		}
		return atomicWrite(filepath.Join(dir, path), b, 0600)
	})
}

func (m *manager) ejectDisk() error {
	b, err := m.run("mount")
	if err != nil {
		return err
	}
	for _, volume := range []string{"BADGER", "Badger2350"} {
		if strings.Contains(string(b), " on /Volumes/"+volume+" (") {
			fmt.Fprintln(m.out, "Ejecting the badge disk for serial access…")
			if _, err := m.run("diskutil", "eject", "/Volumes/"+volume); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *manager) deploy(serial string, config []byte, remove bool) error {
	stage, err := os.MkdirTemp(m.p.data, "badge-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := extractAssets(stage); err != nil {
		return err
	}
	remoteStage := "/state/beacon-" + filepath.Base(stage)
	// Unique staging belongs to this invocation and cannot block later retries.
	args := []string{"connect", serial}
	operation := "deploy.py"
	if remove {
		operation = "restore.py"
	}
	uploads := [][2]string{{"menu/install.py", "install.py"}, {"menu/" + operation, "operation.py"}}
	if !remove {
		if err := atomicWrite(filepath.Join(stage, "config.json"), config, 0600); err != nil {
			return err
		}
		uploads = append(uploads, [][2]string{{"beacon/__init__.py", "app.py"}, {"beacon/capture.py", "capture.py"}, {"beacon/icon.png", "icon.png"}, {"config.json", "config.json"}}...)
	}
	if _, err := m.run("mpremote", "connect", serial, "exec", fmt.Sprintf("import os; from machine import Pin; [Pin(p, Pin.OUT, value=0) for p in (Pin.board.CL0, Pin.board.CL1, Pin.board.CL2, Pin.board.CL3)]; os.mkdir(%q)", remoteStage)); err != nil {
		return err
	}
	for _, pair := range uploads {
		args = append(args, "fs", "cp", filepath.Join(stage, pair[0]), ":"+remoteStage+"/"+pair[1], "+")
	}
	args = append(args, "exec", fmt.Sprintf("exec(open(%q).read(), {'STAGE': %q})", remoteStage+"/operation.py", remoteStage))
	b, err := m.run("mpremote", args...)
	// Remove only known staging files at our unique path, never recovery data.
	names := []string{}
	for _, pair := range uploads {
		names = append(names, pair[1])
	}
	encoded, _ := json.Marshal(names)
	cleanup := fmt.Sprintf(`import os
p=%q
try:
    names=os.listdir(p)
except OSError:
    names=[]
for name in %s:
    if name in names:
        os.remove(p+"/"+name)
try:
    os.rmdir(p)
except OSError:
    pass`, remoteStage, encoded)
	_, cleanupErr := m.run("mpremote", "connect", serial, "exec", cleanup)
	if err != nil {
		return errors.Join(err, cleanupErr)
	}
	if cleanupErr != nil {
		return cleanupErr
	}
	fmt.Fprint(m.out, string(b))
	if remove {
		_, err = m.run("mpremote", "connect", serial, "reset")
		return err
	}
	_, err = m.run("mpremote", "connect", serial, "exec", "--no-follow", `import sys
sys.path.insert(0, "/system/apps")
import beacon
from badgeware import run
try:
    beacon.init()
    run(beacon.update)
finally:
    beacon.on_exit()`)
	return err
}

func pairingConfig(hosts []string, port int, token []byte, usbOnly ...bool) []byte {
	wifi := len(usbOnly) == 0 || !usbOnly[0]
	b, _ := json.Marshal(map[string]any{"hosts": hosts, "port": port, "token": strings.TrimSpace(string(token)), "wifi_enabled": wifi})
	return b
}
