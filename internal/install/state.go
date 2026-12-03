// Package install owns Badge Beacon's per-user installation and macOS service.
package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const label = "dev.badge-beacon.agent"

type paths struct {
	home, data, binary, plist, codex, copilot string
}

func userPaths(home string) paths {
	codex := os.Getenv("CODEX_HOME")
	if codex == "" {
		codex = filepath.Join(home, ".codex")
	}
	copilot := os.Getenv("COPILOT_HOME")
	if copilot == "" {
		copilot = filepath.Join(home, ".copilot")
	}
	return paths{home, filepath.Join(home, ".local", "share", "badge-beacon"),
		filepath.Join(home, ".local", "bin", "badge-beacon"),
		filepath.Join(home, "Library", "LaunchAgents", label+".plist"),
		filepath.Join(codex, "hooks.json"), filepath.Join(copilot, "hooks", "badge-beacon.json")}
}

type settings struct {
	Schema    int                                   `json:"schema"`
	Installed bool                                  `json:"installed"`
	Serial    string                                `json:"serial"`
	USBOnly   bool                                  `json:"usb_only"`
	Port      int                                   `json:"port"`
	Agents    []string                              `json:"agents"`
	Hooks     map[string]map[string]json.RawMessage `json:"hooks"`
	HookPaths map[string]string                     `json:"hook_paths"`
}

type runner func(string, ...string) ([]byte, error)

type manager struct {
	p   paths
	run runner
	out io.Writer
}

func command(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return data, fmt.Errorf("%s: %w: %s", name, err, bytes.TrimSpace(data))
	}
	return data, nil
}

func (m *manager) load() (settings, error) {
	s := settings{Schema: 1, Port: 8787, Hooks: map[string]map[string]json.RawMessage{}}
	b, err := os.ReadFile(filepath.Join(m.p.data, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	if s.Schema != 1 || s.Port < 1 || s.Port > 65535 {
		return s, errors.New("unsupported or invalid installation settings")
	}
	if s.Hooks == nil {
		s.Hooks = map[string]map[string]json.RawMessage{}
	}
	return s, nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace non-regular file: %s", path)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".beacon-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type savedFile struct {
	path   string
	data   []byte
	mode   os.FileMode
	exists bool
}

func snapshot(path string) (savedFile, error) {
	s := savedFile{path: path}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() {
		return s, fmt.Errorf("refusing non-regular file: %s", path)
	}
	s.data, err = os.ReadFile(path)
	s.mode, s.exists = info.Mode().Perm(), true
	return s, err
}

func (s savedFile) restore() error {
	if s.exists {
		return atomicWrite(s.path, s.data, s.mode)
	}
	err := os.Remove(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *manager) backup(s savedFile) error {
	if !s.exists {
		return nil
	}
	dir := filepath.Join(m.p.data, "backups", time.Now().UTC().Format("20060102T150405.000000000"))
	return atomicWrite(filepath.Join(dir, filepath.Base(s.path)), s.data, 0600)
}

func (m *manager) lock() (func(), error) {
	if err := os.MkdirAll(m.p.data, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(m.p.data, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(m.p.data, "install.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another Badge Beacon lifecycle command is running")
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

func shellQuote(s string) string {
	return "'" + string(bytes.ReplaceAll([]byte(s), []byte("'"), []byte("'\"'\"'"))) + "'"
}

// URL is the installed endpoint, or the source-development default.
func URL() string {
	home, err := os.UserHomeDir()
	if err == nil {
		m := manager{p: userPaths(home)}
		if s, err := m.load(); err == nil {
			return fmt.Sprintf("http://127.0.0.1:%d", s.Port)
		}
	}
	return "http://127.0.0.1:8787"
}

// TokenFile is the per-user pairing token created by setup.
func TokenFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(userPaths(home).data, "token")
}
