// Package paths resolves the agent's per-OS install layout, persisted state
// and the activation token embedded in the installer's filename.
package paths

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type Paths struct {
	Root, Bin, State, Outbox, ConnectionsDir, Inbox, Backup, UpdateMarker, UpdateSkip string
}

func ForRoot(root, goos string) Paths {
	bin := "freewhatsapp-agent"
	if goos == "windows" {
		bin += ".exe"
	}
	return Paths{
		Root:           root,
		Bin:            filepath.Join(root, "bin", bin),
		State:          filepath.Join(root, "state.json"),
		Outbox:         filepath.Join(root, "outbox.db"),
		ConnectionsDir: filepath.Join(root, "connections"),
		Inbox:          filepath.Join(root, "inbox"),
		Backup:         filepath.Join(root, "backup"),
		UpdateMarker:   filepath.Join(root, "update-pending.json"),
		UpdateSkip:     filepath.Join(root, "update-skip"),
	}
}

// Default returns the per-user install paths (no admin needed).
func Default() (Paths, error) {
	var root string
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return Paths{}, err
			}
			base = filepath.Join(home, "AppData", "Local")
		}
		root = filepath.Join(base, "FreeWhatsapp")
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}
		root = filepath.Join(home, "Library", "Application Support", "FreeWhatsapp")
	default:
		if x := os.Getenv("XDG_DATA_HOME"); x != "" {
			root = filepath.Join(x, "freewhatsapp")
			break
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}
		root = filepath.Join(home, ".local", "share", "freewhatsapp")
	}
	return ForRoot(root, runtime.GOOS), nil
}

func (p Paths) Connection(id string) string { return filepath.Join(p.ConnectionsDir, id) }

// ConnectionIDs lists the connection folders on disk (stray files and dot entries ignored), sorted.
func (p Paths) ConnectionIDs() ([]string, error) {
	entries, err := os.ReadDir(p.ConnectionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	return ids, err
}

type State struct {
	GatewayURL string `json:"gateway_url"`
	DeviceID   string `json:"device_id"`
	Credential string `json:"credential"`
}

// LoadState returns an error wrapping os.ErrNotExist when the file is absent.
func LoadState(path string) (State, error) {
	var s State
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

func SaveState(path string, s State) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after successful rename
	// CreateTemp already creates the file 0600.
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

var tokenRe = regexp.MustCompile(`^FreeWhatsapp-Setup-([a-z2-7]{32})(?: \(\d+\))?(?:\.exe)?$`)

// TokenFromExecutable handles both separators regardless of host OS.
func TokenFromExecutable(path string) (string, bool) {
	name := path[strings.LastIndexAny(path, `/\`)+1:]
	m := tokenRe.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}
