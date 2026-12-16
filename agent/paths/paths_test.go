package paths

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
)

const tok = "abcdefghijklmnopqrstuvwxyz234567"

func TestTokenFromExecutable(t *testing.T) {
	for _, p := range []string{
		`C:\Users\x\Downloads\FreeWhatsapp-Setup-` + tok + `.exe`,
		`C:\Users\x\Downloads\FreeWhatsapp-Setup-` + tok + ` (1).exe`,
		"/home/x/FreeWhatsapp-Setup-" + tok,
	} {
		if got, ok := TokenFromExecutable(p); !ok || got != tok {
			t.Errorf("%q: got %q %v", p, got, ok)
		}
	}
	for _, p := range []string{
		"freewhatsapp-agent",
		"FreeWhatsapp-Setup-" + strings.ToUpper(tok) + ".exe",
		"FreeWhatsapp-Setup-" + tok + "a.exe",
	} {
		if _, ok := TokenFromExecutable(p); ok {
			t.Errorf("%q should not match", p)
		}
	}
}

func TestStateRoundTripPerm(t *testing.T) {
	path := t.TempDir() + "/state.json"
	want := State{GatewayURL: "http://g", DeviceID: "d1", Credential: "c"}
	if err := SaveState(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(path)
	if err != nil || got != want {
		t.Fatalf("got %+v %v", got, err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("perm %v", fi.Mode().Perm())
		}
	}
	if _, err := LoadState(path + ".none"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
}

func TestForRootWindowsExe(t *testing.T) {
	if !strings.HasSuffix(ForRoot("/r", "windows").Bin, ".exe") {
		t.Fatal("no .exe")
	}
	if strings.HasSuffix(ForRoot("/r", "linux").Bin, ".exe") {
		t.Fatal("unexpected .exe")
	}
}
