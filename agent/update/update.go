// Package update implements the agent's signed self-update: manifest fetch,
// staged rollout, sha256 + ed25519 verification, binary swap keeping .old,
// and a post-update health check that rolls back on failure.
package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/minio/selfupdate"
	"golang.org/x/mod/semver"
	_ "modernc.org/sqlite"

	"freewhatsapp/agent/paths"
)

// Set at build time via -ldflags -X.
var (
	Version      = "v0.0.0-dev"
	PublicKeyB64 = ""
)

const (
	maxManifest = 1 << 20
	maxBinary   = 200 << 20
)

var httpClient = &http.Client{Timeout: 5 * time.Minute}

type Asset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Sig    string `json:"sig"` // base64 ed25519 signature over the binary bytes
}

type Manifest struct {
	Version string           `json:"version"`
	Rollout int              `json:"rollout"`
	Assets  map[string]Asset `json:"assets"` // key "<goos>-<goarch>"
}

type Marker struct {
	From    string         `json:"from"`
	To      string         `json:"to"`
	Started time.Time      `json:"started"`
	Schemas map[string]int `json:"schemas"` // connection id -> whatsmeow schema version at backup time
}

func get(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("update: unsupported url scheme %q", u.Scheme)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update: GET %s: status %d", u.Redacted(), resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("update: GET %s: body exceeds %d bytes", u.Redacted(), limit)
	}
	return b, nil
}

func Fetch(ctx context.Context, url string) (Manifest, error) {
	var m Manifest
	b, err := get(ctx, url, maxManifest)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

func bucket(deviceID string) int {
	h := sha256.Sum256([]byte(deviceID))
	return int(binary.BigEndian.Uint16(h[:2])) % 100
}

func Eligible(m Manifest, current, deviceID string) bool {
	return semver.Compare(m.Version, current) > 0 && bucket(deviceID) < m.Rollout
}

func Verify(pub ed25519.PublicKey, bin []byte, a Asset) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("update: invalid public key")
	}
	sum := sha256.Sum256(bin)
	if hex.EncodeToString(sum[:]) != strings.ToLower(a.SHA256) {
		return errors.New("update: sha256 mismatch")
	}
	sig, err := base64.StdEncoding.DecodeString(a.Sig)
	if err != nil {
		return fmt.Errorf("update: bad signature encoding: %w", err)
	}
	if !ed25519.Verify(pub, bin, sig) {
		return errors.New("update: bad signature")
	}
	return nil
}

func publicKey() (ed25519.PublicKey, error) {
	k, err := base64.StdEncoding.DecodeString(PublicKeyB64)
	if err != nil || len(k) != ed25519.PublicKeySize {
		return nil, errors.New("update: public key not configured or invalid")
	}
	return k, nil
}

func Apply(bin []byte, target string) error {
	return selfupdate.Apply(bytes.NewReader(bin), selfupdate.Options{TargetPath: target, OldSavePath: target + ".old"})
}

func openDB(path string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
}

func schemaVersion(path string) (int, error) {
	db, err := openDB(path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v sql.NullInt64
	err = db.QueryRow("SELECT MAX(version) FROM whatsmeow_version").Scan(&v)
	return int(v.Int64), err
}

// snapshot writes a consistent copy of src (WAL included) to dest.
func snapshot(src, dest string) error {
	db, err := openDB(src)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec("VACUUM INTO ?", dest)
	return err
}

func backupDir(p paths.Paths, from string) string { return filepath.Join(p.Backup, from) }

// Prepare backs up every connection's wa.db and records its schema version
// in the update marker, so HealthCheck can roll back.
func Prepare(p paths.Paths, from, to string) error {
	dbs, err := filepath.Glob(filepath.Join(p.ConnectionsDir, "*", "wa.db"))
	if err != nil {
		return err
	}
	dir := backupDir(p, from)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	m := Marker{From: from, To: to, Started: time.Now().UTC(), Schemas: map[string]int{}}
	for _, db := range dbs {
		id := filepath.Base(filepath.Dir(db))
		v, err := schemaVersion(db)
		if err != nil {
			return fmt.Errorf("update: schema version of %s: %w", id, err)
		}
		if err := snapshot(db, filepath.Join(dir, id+".db")); err != nil {
			return fmt.Errorf("update: backup %s: %w", id, err)
		}
		m.Schemas[id] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := p.UpdateMarker + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return replaceFile(tmp, p.UpdateMarker)
}

// replaceFile renames src over dst. Windows refuses to rename over an existing
// (or running) file but allows renaming it aside, so dst is moved out first.
func replaceFile(src, dst string) error {
	if os.Rename(src, dst) == nil {
		return nil
	}
	aside := dst + ".del"
	_ = os.Remove(aside)
	if err := os.Rename(dst, aside); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		_ = os.Rename(aside, dst)
		return err
	}
	_ = os.Remove(aside) // fails on Windows for a running exe; harmless leftover
	return nil
}

// HealthCheck runs at startup. Without a pending update marker it is a no-op.
// If, within timeout of the marker's Started time, connected() is true and this
// process has been up for minUptime, the update is committed (a build that
// connects and then crashes must not be accepted; a window already past rolls
// back at once). Otherwise
// the previous binary and any DB whose schema changed are restored and
// rolledBack is true (the caller exits 1 so the OS restarts the old version).
//
// Contract: on failure closeStores (if non-nil) is called before any DB file is
// touched and must close every WhatsApp session and its store, so no handle
// can write to wa.db (or its journal) while it is replaced; on Windows open
// files cannot be replaced at all. The agent must not reopen them afterwards.
func HealthCheck(ctx context.Context, p paths.Paths, connected func() bool, timeout, minUptime time.Duration, closeStores func()) (rolledBack bool, err error) {
	start := time.Now()
	m, ok, err := readMarker(p)
	if !ok || err != nil {
		return false, err
	}

	fail := func() (bool, error) {
		if closeStores != nil {
			closeStores()
		}
		return true, rollback(p, m)
	}
	// The window counts from the update, not from this start: a crash-looping
	// binary must not get a fresh window on every restart.
	left := time.Until(m.Started.Add(timeout))
	if left <= 0 {
		return fail()
	}
	deadline := time.NewTimer(left)
	defer deadline.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for !connected() || time.Since(start) < minUptime {
		select {
		case <-ctx.Done():
			return false, ctx.Err() // marker stays; the next start re-checks
		case <-deadline.C:
			return fail()
		case <-tick.C:
		}
	}
	// Marker first: leftovers without a marker are just garbage, never a bogus rollback.
	if err := os.Remove(p.UpdateMarker); err != nil {
		return false, err
	}
	return false, errors.Join(removeIfExists(p.Bin+".old"), os.RemoveAll(backupDir(p, m.From)))
}

func readMarker(p paths.Paths) (m Marker, ok bool, err error) {
	raw, err := os.ReadFile(p.UpdateMarker)
	if errors.Is(err, os.ErrNotExist) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, false, fmt.Errorf("update: corrupt marker: %w", err)
	}
	return m, true, nil
}

// Overdue reports whether a pending update's health window has already expired,
// so HealthCheck would roll back at once (callers run it before opening stores).
func Overdue(p paths.Paths, timeout time.Duration) bool {
	m, ok, _ := readMarker(p)
	return ok && !time.Now().Before(m.Started.Add(timeout))
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func rollback(p paths.Paths, m Marker) error {
	if err := replaceFile(p.Bin+".old", p.Bin); err != nil {
		return fmt.Errorf("update: restore binary: %w", err)
	}
	var errs []error
	for id, recorded := range m.Schemas {
		db := filepath.Join(p.Connection(id), "wa.db")
		if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
			continue // connection removed since the update
		}
		if cur, err := schemaVersion(db); err == nil && cur == recorded {
			continue // same schema: the old binary can use it, keep the newer data
		}
		if err := restoreDB(filepath.Join(backupDir(p, m.From), id+".db"), db); err != nil {
			errs = append(errs, fmt.Errorf("update: restore %s: %w", id, err))
		}
	}
	// Loop must not reinstall the version that just failed.
	errs = append(errs, os.WriteFile(p.UpdateSkip, []byte(m.To), 0o600))
	// The old binary is back, so the marker must go even if a DB failed:
	// a second rollback would find no .old.
	errs = append(errs, removeIfExists(p.UpdateMarker))
	return errors.Join(errs...)
}

func restoreDB(backup, db string) error {
	b, err := os.ReadFile(backup)
	if err != nil {
		return err
	}
	tmp := db + ".restore"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	// A stale WAL or hot journal would be replayed onto the restored file.
	if err := errors.Join(removeIfExists(db+"-wal"), removeIfExists(db+"-shm"), removeIfExists(db+"-journal")); err != nil {
		return err
	}
	return replaceFile(tmp, db)
}

// Loop checks for updates once after initialDelay, then every interval or on
// trigger and, when one is eligible and verified, installs it and calls restart.
func Loop(ctx context.Context, manifestURL, deviceID string, p paths.Paths, trigger <-chan struct{}, initialDelay, interval time.Duration, restart func()) {
	pub, err := publicKey()
	if err != nil {
		log.Printf("update: disabled: %v", err)
		return
	}
	next := time.NewTimer(initialDelay)
	defer next.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
		case <-trigger:
		}
		next.Reset(interval) // Go 1.23+ timers: Reset needs no drain
		applied, err := check(ctx, manifestURL, deviceID, p, pub)
		if err != nil {
			log.Printf("update: %v", err)
			continue
		}
		if applied {
			restart()
			return
		}
	}
}

func check(ctx context.Context, manifestURL, deviceID string, p paths.Paths, pub ed25519.PublicKey) (bool, error) {
	m, err := Fetch(ctx, manifestURL)
	if err != nil {
		return false, fmt.Errorf("fetch manifest: %w", err)
	}
	if !Eligible(m, Version, deviceID) {
		return false, nil
	}
	if skip, _ := os.ReadFile(p.UpdateSkip); string(skip) == m.Version {
		return false, nil // rolled back before; wait for a newer release
	}
	a, ok := m.Assets[runtime.GOOS+"-"+runtime.GOARCH]
	if !ok {
		return false, fmt.Errorf("no asset for %s-%s in %s", runtime.GOOS, runtime.GOARCH, m.Version)
	}
	bin, err := get(ctx, a.URL, maxBinary)
	if err != nil {
		return false, fmt.Errorf("download %s: %w", m.Version, err)
	}
	if err := Verify(pub, bin, a); err != nil {
		return false, fmt.Errorf("%s rejected: %w", m.Version, err)
	}
	if err := Prepare(p, Version, m.Version); err != nil {
		return false, fmt.Errorf("prepare %s: %w", m.Version, err)
	}
	if err := Apply(bin, p.Bin); err != nil {
		_ = os.Remove(p.UpdateMarker)
		return false, fmt.Errorf("apply %s: %w", m.Version, err)
	}
	_ = os.Remove(p.UpdateSkip) // a different version: the skip no longer applies
	log.Printf("update: installed %s (from %s), restarting", m.Version, Version)
	return true, nil
}
