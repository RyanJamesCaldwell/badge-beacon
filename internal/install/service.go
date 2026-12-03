package install

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func xmlText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func ownedPlist(data []byte, binary string) bool {
	d := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	var program, jobLabel string
	var arguments []string
	seen := map[string]bool{}
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		switch value := token.(type) {
		case xml.StartElement:
			if value.Name.Local == "dict" {
				depth++
				continue
			}
			if depth != 1 || value.Name.Local != "key" {
				continue
			}
			var key string
			if d.DecodeElement(&key, &value) != nil {
				return false
			}
			var start xml.StartElement
			for {
				next, err := d.Token()
				if err != nil {
					return false
				}
				if e, ok := next.(xml.StartElement); ok {
					start = e
					break
				}
				if _, ok := next.(xml.CharData); !ok {
					return false
				}
			}
			if seen[key] {
				return false
			}
			seen[key] = true
			switch key {
			case "Program", "Label":
				if start.Name.Local != "string" {
					return false
				}
				var text string
				if d.DecodeElement(&text, &start) != nil {
					return false
				}
				if key == "Program" {
					program = text
				} else {
					jobLabel = text
				}
			case "ProgramArguments":
				if start.Name.Local != "array" {
					return false
				}
				var a struct {
					Strings []string `xml:"string"`
				}
				if d.DecodeElement(&a, &start) != nil {
					return false
				}
				arguments = a.Strings
			default:
				if d.Skip() != nil {
					return false
				}
			}
		case xml.EndElement:
			if value.Name.Local == "dict" {
				depth--
			}
		}
	}
	if !seen["Program"] && len(arguments) > 0 {
		program = arguments[0]
	}
	return program == binary && jobLabel == label
}

func (m *manager) plist(s settings) []byte {
	listen := fmt.Sprintf(":%d", s.Port)
	if s.USBOnly {
		listen = fmt.Sprintf("127.0.0.1:%d", s.Port)
	}
	args := []string{m.p.binary, "serve", "--listen", listen, "--token-file", filepath.Join(m.p.data, "token")}
	if s.Serial != "" {
		args = append(args, "--serial", s.Serial)
	}
	var a strings.Builder
	for _, arg := range args {
		fmt.Fprintf(&a, "<string>%s</string>\n", xmlText(arg))
	}
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array>%s</array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ThrottleInterval</key><integer>10</integer>
<key>ProcessType</key><string>Background</string>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
<key>Umask</key><integer>63</integer>
</dict></plist>
`, label, a.String(), xmlText(filepath.Join(m.p.data, "daemon.log")), xmlText(filepath.Join(m.p.data, "daemon.log"))))
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func (m *manager) serviceInfo(name string) ([]byte, bool) {
	b, err := m.run("launchctl", "list", name)
	return b, err == nil
}

func servicePID(info []byte) int {
	for _, line := range strings.Split(string(info), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, `"PID" = `) {
			pid, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(line, `"PID" = `), ";"))
			return pid
		}
	}
	return 0
}

func launchArguments(info []byte) []string {
	var arguments []string
	inArray := false
	for _, line := range strings.Split(string(info), "\n") {
		line = strings.TrimSpace(line)
		if line == `"ProgramArguments" = (` {
			inArray = true
			continue
		}
		if !inArray {
			continue
		}
		if line == ");" {
			break
		}
		value, err := strconv.Unquote(strings.TrimSuffix(line, ";"))
		if err != nil {
			return nil
		}
		arguments = append(arguments, value)
	}
	return arguments
}

func hasProgram(info []byte, binary string) bool {
	// launchctl list emits the program as a quoted scalar on its own line.
	for _, line := range strings.Split(string(info), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), `"Program" = `) {
			return strings.TrimSpace(line) == `"Program" = `+strconv.Quote(binary)+`;`
		}
	}
	// bootstrap plists using ProgramArguments omit the redundant Program key.
	arguments := launchArguments(info)
	return len(arguments) > 0 && arguments[0] == binary
}

func (m *manager) ownedServices() ([]string, error) {
	var names []string
	if info, loaded := m.serviceInfo(label); loaded {
		if !hasProgram(info, m.p.binary) {
			return nil, errors.New("the Badge Beacon launchd label belongs to another executable; refusing to replace it")
		}
		names = append(names, label)
	}
	return names, nil
}

func (m *manager) stopServices(names []string) error {
	for _, name := range names {
		if _, err := m.run("launchctl", "bootout", domain()+"/"+name); err != nil {
			return err
		}
	}
	return nil
}

func (m *manager) startService() error {
	file, err := snapshot(m.p.plist)
	if err != nil {
		return err
	}
	if !file.exists || !ownedPlist(file.data, m.p.binary) {
		return errors.New("refusing to start an unowned or missing Badge Beacon service plist; rerun setup")
	}
	_, err = m.run("launchctl", "bootstrap", domain(), m.p.plist)
	return err
}

func (m *manager) restoreServices(names []string) error {
	if len(names) == 0 {
		return nil
	}
	return m.startService()
}

func portFree(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
	if err != nil {
		return true
	}
	_ = c.Close()
	return false
}

func waitPortFree(port int) error {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if portFree(port) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("port %d is still occupied; no unrelated process was stopped", port)
}
