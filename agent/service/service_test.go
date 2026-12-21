package service

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/unicode"
)

var spec = Spec{Exec: "/opt/fw/agent", Args: []string{"run", "--x"}, LogPath: "/tmp/fw.log"}

func TestLaunchdPlist(t *testing.T) {
	p := string(LaunchdPlist(spec))
	for _, w := range []string{"<key>KeepAlive</key>", "<key>RunAtLoad</key>", "<true/>", "<string>/opt/fw/agent</string>", "<string>run</string>", "<string>--x</string>", "<key>StandardOutPath</key>", "<string>/tmp/fw.log</string>", "<string>" + LaunchdLabel + "</string>"} {
		if !strings.Contains(p, w) {
			t.Errorf("missing %q in\n%s", w, p)
		}
	}
}

func TestLaunchdPlistEscapes(t *testing.T) {
	p := string(LaunchdPlist(Spec{Exec: "/Users/a b/R&D/agent", LogPath: "/l"}))
	if !strings.Contains(p, "<string>/Users/a b/R&amp;D/agent</string>") {
		t.Errorf("not escaped:\n%s", p)
	}
}

func TestSystemdUnit(t *testing.T) {
	u := string(SystemdUnit(Spec{Exec: "/opt/fw/agent", Args: []string{"run"}}))
	for _, w := range []string{"Restart=always", "RestartSec=5", "WantedBy=default.target", "ExecStart=/opt/fw/agent run\n"} {
		if !strings.Contains(u, w) {
			t.Errorf("missing %q in\n%s", w, u)
		}
	}
	u = string(SystemdUnit(Spec{Exec: "/opt/my dir/agent", Args: []string{`a"b`, "run"}}))
	if !strings.Contains(u, `ExecStart="/opt/my dir/agent" "a\"b" run`) {
		t.Errorf("quoting wrong:\n%s", u)
	}
}

func TestSchtasksXML(t *testing.T) {
	b := SchtasksXML(Spec{Exec: `C:\Program Files\fw & co\agent.exe`, Args: []string{"run"}})
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE {
		t.Fatalf("no BOM")
	}
	d, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(b)
	if err != nil {
		t.Fatal(err)
	}
	x := string(d)
	for _, w := range []string{`encoding="UTF-16"`, "<LogonTrigger>", "<Count>999</Count>", "<Interval>PT1M</Interval>", "<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>", "<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>", "<LogonType>InteractiveToken</LogonType>", "<RunLevel>LeastPrivilege</RunLevel>", "fw &amp; co"} {
		if !strings.Contains(x, w) {
			t.Errorf("missing %q in\n%s", w, x)
		}
	}
}
