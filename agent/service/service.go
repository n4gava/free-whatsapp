// Package service installs the agent as a per-user service (no admin rights):
// launchd LaunchAgent, systemd --user, or a Windows Scheduled Task at logon.
package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/text/encoding/unicode"
)

const (
	LaunchdLabel    = "com.freewhatsapp.agent"
	SystemdUnitName = "freewhatsapp-agent.service"
	WindowsTaskName = "FreeWhatsapp Agent"
)

type Spec struct {
	Exec    string
	Args    []string
	LogPath string
}

func xesc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func LaunchdPlist(s Spec) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + LaunchdLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{s.Exec}, s.Args...) {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xesc(a))
	}
	fmt.Fprintf(&b, `	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%[1]s</string>
	<key>StandardErrorPath</key>
	<string>%[1]s</string>
</dict>
</plist>
`, xesc(s.LogPath))
	return b.Bytes()
}

// quoteIf wraps in double quotes (escaping \ and ") only when needed; used by systemd and schtasks.
func quoteIf(a string, escapeBackslash bool) string {
	if a != "" && !strings.ContainsAny(a, " \t\"\\") {
		return a
	}
	if escapeBackslash {
		a = strings.ReplaceAll(a, `\`, `\\`)
	}
	return `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
}

func SystemdUnit(s Spec) []byte {
	parts := []string{quoteIf(s.Exec, true)}
	for _, a := range s.Args {
		parts = append(parts, quoteIf(a, true))
	}
	return []byte(`[Unit]
Description=FreeWhatsapp Agent

[Service]
ExecStart=` + strings.Join(parts, " ") + `
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`)
}

func SchtasksXML(s Spec) []byte {
	uid := ""
	if u, err := user.Current(); err == nil {
		uid = u.Username // DOMAIN\user on Windows
	}
	// Windows command lines: only quote args with spaces; backslashes stay literal.
	args := make([]string, len(s.Args))
	for i, a := range s.Args {
		if strings.ContainsAny(a, " \t") {
			a = `"` + a + `"`
		}
		args[i] = a
	}
	x := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%[1]s</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%[1]s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%[2]s</Command>
      <Arguments>%[3]s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xesc(uid), xesc(s.Exec), xesc(strings.Join(args, " ")))
	// shortcut: ignoring encode error, UTF-16 encoding of a Go string cannot fail.
	b, _ := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(x))
	return b
}

func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

func write(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func unsupported() error { return fmt.Errorf("service: unsupported OS %s", runtime.GOOS) }

func Install(s Spec) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	switch runtime.GOOS {
	case "darwin":
		plist := filepath.Join(home, "Library", "LaunchAgents", LaunchdLabel+".plist")
		if s.LogPath != "" {
			if err := os.MkdirAll(filepath.Dir(s.LogPath), 0o755); err != nil {
				return err
			}
		}
		if err := write(plist, LaunchdPlist(s)); err != nil {
			return err
		}
		domain := "gui/" + strconv.Itoa(os.Getuid())
		_ = run("launchctl", "bootout", domain+"/"+LaunchdLabel) // not loaded yet is fine
		return run("launchctl", "bootstrap", domain, plist)
	case "linux":
		if err := write(filepath.Join(home, ".config", "systemd", "user", SystemdUnitName), SystemdUnit(s)); err != nil {
			return err
		}
		if err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		return run("systemctl", "--user", "enable", "--now", SystemdUnitName)
	case "windows":
		f, err := os.CreateTemp("", "fwagent-task-*.xml")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if _, err := f.Write(SchtasksXML(s)); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := run("schtasks", "/Create", "/F", "/TN", WindowsTaskName, "/XML", f.Name()); err != nil {
			return err
		}
		return run("schtasks", "/Run", "/TN", WindowsTaskName)
	}
	return unsupported()
}

// Uninstall removes the service; "not installed" is not an error.
func Uninstall() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	rm := func(p string) error {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	switch runtime.GOOS {
	// The definition goes before the stop: when the agent uninstalls itself, the stop kills this process.
	case "darwin":
		err := rm(filepath.Join(home, "Library", "LaunchAgents", LaunchdLabel+".plist"))
		_ = run("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+LaunchdLabel)
		return err
	case "linux":
		_ = run("systemctl", "--user", "disable", SystemdUnitName)
		err := rm(filepath.Join(home, ".config", "systemd", "user", SystemdUnitName))
		_ = run("systemctl", "--user", "daemon-reload")
		_ = run("systemctl", "--user", "stop", SystemdUnitName)
		return err
	case "windows":
		// shortcut: the running exe cannot be deleted on Windows, so it stays in Root until a manual cleanup.
		_ = run("schtasks", "/Delete", "/F", "/TN", WindowsTaskName) // missing task is fine
		_ = run("schtasks", "/End", "/TN", WindowsTaskName)
		return nil
	}
	return unsupported()
}
