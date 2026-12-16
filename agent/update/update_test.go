package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"freewhatsapp/agent/paths"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

func signedAsset(t *testing.T, priv ed25519.PrivateKey, bin []byte) Asset {
	t.Helper()
	sum := sha256.Sum256(bin)
	return Asset{SHA256: hex.EncodeToString(sum[:]), Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, bin))}
}

func TestVerifyRejectsTampered(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("agent binary v2")
	a := signedAsset(t, priv, bin)

	if err := Verify(pub, bin, a); err != nil {
		t.Fatalf("valid binary rejected: %v", err)
	}
	tampered := append([]byte(nil), bin...)
	tampered[0] ^= 0xff
	if err := Verify(pub, tampered, a); err == nil {
		t.Fatal("tampered binary accepted")
	}
	if err := Verify(pub, bin, signedAsset(t, otherPriv, bin)); err == nil {
		t.Fatal("signature from another key accepted")
	}
	if err := Verify(nil, bin, a); err == nil {
		t.Fatal("empty public key accepted")
	}
}

func TestEligible(t *testing.T) {
	m := Manifest{Version: "v1.2.0", Rollout: 100}
	if Eligible(m, "v1.2.0", "dev-1") {
		t.Fatal("same version eligible")
	}
	if !Eligible(m, "v1.1.0", "dev-1") {
		t.Fatal("newer version with rollout 100 not eligible")
	}
	m.Rollout = 0
	if Eligible(m, "v1.1.0", "dev-1") {
		t.Fatal("rollout 0 eligible")
	}
	m.Rollout = 50
	first := Eligible(m, "v1.1.0", "dev-xyz")
	for i := 0; i < 10; i++ {
		if Eligible(m, "v1.1.0", "dev-xyz") != first {
			t.Fatal("same deviceID gave different results")
		}
	}
}

func TestApplyKeepsOld(t *testing.T) {
	target := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(target, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Apply([]byte("v2"), target); err != nil {
		t.Fatal(err)
	}
	assertFile(t, target, "v2")
	assertFile(t, target+".old", "v1")
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Fatalf("%s = %q, want %q", path, b, want)
	}
}

func testPaths(t *testing.T) paths.Paths {
	t.Helper()
	p := paths.ForRoot(t.TempDir(), runtime.GOOS)
	if err := os.MkdirAll(filepath.Dir(p.Bin), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func testDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	// Same DSN as agent/wa/session.go (rollback-journal mode).
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func newConnDB(t *testing.T, p paths.Paths, id string) string {
	t.Helper()
	dir := p.Connection(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "wa.db")
	db := testDB(t, path)
	exec(t, db, "CREATE TABLE whatsmeow_version (version INTEGER, compat INTEGER)")
	exec(t, db, "INSERT INTO whatsmeow_version VALUES (5, 5)")
	exec(t, db, "CREATE TABLE x (v TEXT)")
	exec(t, db, "INSERT INTO x VALUES ('old')")
	db.Close()
	return path
}

func countX(t *testing.T, path string) int {
	t.Helper()
	var n int
	if err := testDB(t, path).QueryRow("SELECT COUNT(*) FROM x").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestHealthRollbackRestoresOnlyChangedSchema(t *testing.T) {
	p := testPaths(t)
	a := newConnDB(t, p, "a")
	b := newConnDB(t, p, "b")
	if err := Prepare(p, "v1.0.0", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	// Simulate Apply: the new binary is in place and the old one kept.
	os.WriteFile(p.Bin, []byte("new"), 0o755)
	os.WriteFile(p.Bin+".old", []byte("old"), 0o755)

	// The new version upgrades A's schema; both get new rows. Handles stay open
	// as in a running agent until HealthCheck asks to close the stores.
	dbA, dbB := testDB(t, a), testDB(t, b)
	exec(t, dbA, "UPDATE whatsmeow_version SET version = 6")
	exec(t, dbA, "INSERT INTO x VALUES ('new')")
	exec(t, dbB, "INSERT INTO x VALUES ('new')")

	closed := false
	closeStores := func() {
		closed = true
		var n int
		if err := dbA.QueryRow("SELECT COUNT(*) FROM x").Scan(&n); err != nil || n != 2 {
			t.Errorf("closeStores called after restore started: rows=%d err=%v", n, err)
		}
		assertFile(t, p.Bin, "new")
		dbA.Close()
		dbB.Close()
	}

	rolledBack, err := HealthCheck(context.Background(), p, func() bool { return false }, 50*time.Millisecond, 0, closeStores)
	if err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Fatal("closeStores not called")
	}
	if !rolledBack {
		t.Fatal("expected rollback")
	}
	if n := countX(t, a); n != 1 {
		t.Fatalf("A rows = %d, want 1 (restored)", n)
	}
	if n := countX(t, b); n != 2 {
		t.Fatalf("B rows = %d, want 2 (kept)", n)
	}
	assertFile(t, p.Bin, "old")
	if _, err := os.Stat(p.UpdateMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker still present: %v", err)
	}
}

func TestHealthSuccessCleansUp(t *testing.T) {
	p := testPaths(t)
	newConnDB(t, p, "a")
	if err := Prepare(p, "v1.0.0", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p.Bin, []byte("new"), 0o755)
	os.WriteFile(p.Bin+".old", []byte("old"), 0o755)

	rolledBack, err := HealthCheck(context.Background(), p, func() bool { return true }, time.Minute, 0, func() { t.Error("closeStores called on success") })
	if err != nil || rolledBack {
		t.Fatalf("rolledBack=%v err=%v", rolledBack, err)
	}
	for _, path := range []string{p.UpdateMarker, p.Bin + ".old", filepath.Join(p.Backup, "v1.0.0")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still present: %v", path, err)
		}
	}
	assertFile(t, p.Bin, "new")
}

func TestHealthNoMarkerIsNoop(t *testing.T) {
	rolledBack, err := HealthCheck(context.Background(), testPaths(t), func() bool { return false }, time.Millisecond, 0, nil)
	if err != nil || rolledBack {
		t.Fatalf("rolledBack=%v err=%v", rolledBack, err)
	}
}

func TestLoopAppliesSignedUpdate(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	setKey(t, base64.StdEncoding.EncodeToString(pub))
	p := testPaths(t)
	newConnDB(t, p, "a")
	os.WriteFile(p.Bin, []byte("v1"), 0o755)

	bin := []byte("v2 binary")
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := signedAsset(t, priv, bin)
	a.URL = srv.URL + "/bin"
	mux.HandleFunc("/bin", func(w http.ResponseWriter, r *http.Request) { w.Write(bin) })
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(Manifest{Version: "v9.0.0", Rollout: 100,
			Assets: map[string]Asset{runtime.GOOS + "-" + runtime.GOARCH: a}})
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	restarted := make(chan struct{})
	trigger := make(chan struct{}, 1)
	trigger <- struct{}{}
	go Loop(ctx, srv.URL+"/manifest.json", "dev-1", p, trigger, time.Hour, time.Hour, func() { close(restarted) })
	select {
	case <-restarted:
	case <-ctx.Done():
		t.Fatal("restart not called")
	}
	assertFile(t, p.Bin, "v2 binary")
	assertFile(t, p.Bin+".old", "v1")
	var m Marker
	raw, err := os.ReadFile(p.UpdateMarker)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.To != "v9.0.0" || m.Schemas["a"] != 5 {
		t.Fatalf("marker = %+v err=%v", m, err)
	}
}

func TestLoopRejectsBadSignature(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	setKey(t, base64.StdEncoding.EncodeToString(pub))
	p := testPaths(t)
	os.WriteFile(p.Bin, []byte("v1"), 0o755)

	bin := []byte("evil")
	fetched := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bin" {
			w.Write(bin)
			fetched <- struct{}{}
			return
		}
		a := signedAsset(t, otherPriv, bin)
		a.URL = "http://" + r.Host + "/bin"
		json.NewEncoder(w).Encode(Manifest{Version: "v9.0.0", Rollout: 100,
			Assets: map[string]Asset{runtime.GOOS + "-" + runtime.GOARCH: a}})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	trigger := make(chan struct{}) // unbuffered: a send returns only when Loop is idle
	done := make(chan struct{})
	go func() {
		Loop(ctx, srv.URL+"/m", "dev-1", p, trigger, time.Hour, time.Hour, func() { t.Error("restart called") })
		close(done)
	}()
	trigger <- struct{}{}
	<-fetched
	trigger <- struct{}{} // received only after the first check finished
	cancel()
	<-done
	assertFile(t, p.Bin, "v1")
	if _, err := os.Stat(p.UpdateMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("marker written for rejected update")
	}
}

func TestLoopRefusesWithoutKey(t *testing.T) {
	setKey(t, "")
	done := make(chan struct{})
	go func() {
		Loop(context.Background(), "http://127.0.0.1:1/m", "dev-1", testPaths(t), nil, time.Millisecond, time.Millisecond, func() {})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop ran without a public key")
	}
}

func setKey(t *testing.T, k string) {
	t.Helper()
	old := PublicKeyB64
	PublicKeyB64 = k
	t.Cleanup(func() { PublicKeyB64 = old })
}

func TestLoopChecksAfterInitialDelay(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	setKey(t, base64.StdEncoding.EncodeToString(pub))
	fetched := make(chan time.Time, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched <- time.Now()
		json.NewEncoder(w).Encode(Manifest{Version: "v0.0.1", Rollout: 100}) // not newer: no apply
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	go Loop(ctx, srv.URL+"/m", "dev-1", testPaths(t), nil, 100*time.Millisecond, time.Hour, func() { t.Error("restart called") })
	select {
	case at := <-fetched:
		if at.Sub(start) < 100*time.Millisecond {
			t.Fatalf("first check after %s, before initialDelay", at.Sub(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no check after initialDelay without a trigger")
	}
	select {
	case <-fetched:
		t.Fatal("second check before interval")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestHealthExpiredWindowRollsBackImmediately(t *testing.T) {
	p := testPaths(t)
	newConnDB(t, p, "a")
	if err := Prepare(p, "v1.0.0", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	// The update started 3 min ago and the new binary kept crashing since.
	raw, _ := os.ReadFile(p.UpdateMarker)
	var m Marker
	json.Unmarshal(raw, &m)
	m.Started = time.Now().Add(-3 * time.Minute)
	raw, _ = json.Marshal(m)
	os.WriteFile(p.UpdateMarker, raw, 0o600)
	os.WriteFile(p.Bin, []byte("new"), 0o755)
	os.WriteFile(p.Bin+".old", []byte("old"), 0o755)

	if !Overdue(p, 2*time.Minute) {
		t.Fatal("Overdue = false for an expired window")
	}
	start := time.Now()
	rolledBack, err := HealthCheck(context.Background(), p, func() bool { return true }, 2*time.Minute, 0, nil)
	if err != nil || !rolledBack {
		t.Fatalf("rolledBack=%v err=%v", rolledBack, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("rollback took %s", d)
	}
	assertFile(t, p.Bin, "old")
	if Overdue(p, 2*time.Minute) {
		t.Fatal("Overdue = true after rollback removed the marker")
	}
}

func TestOverdueFreshMarker(t *testing.T) {
	p := testPaths(t)
	if Overdue(p, time.Minute) {
		t.Fatal("Overdue without marker")
	}
	if err := Prepare(p, "v1.0.0", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	if Overdue(p, time.Minute) {
		t.Fatal("Overdue for a marker inside its window")
	}
}

func TestHealthCommitsOnlyAfterMinUptime(t *testing.T) {
	p := testPaths(t)
	newConnDB(t, p, "a")
	if err := Prepare(p, "v1.0.0", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p.Bin, []byte("new"), 0o755)
	os.WriteFile(p.Bin+".old", []byte("old"), 0o755)

	// Connected at once but the process dies at 100ms, before minUptime: no commit.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	rolledBack, err := HealthCheck(ctx, p, func() bool { return true }, time.Minute, 200*time.Millisecond, nil)
	if rolledBack || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("rolledBack=%v err=%v", rolledBack, err)
	}
	if _, err := os.Stat(p.UpdateMarker); err != nil {
		t.Fatalf("marker committed before minUptime: %v", err)
	}
	assertFile(t, p.Bin+".old", "old")

	// A run that stays up past minUptime commits.
	rolledBack, err = HealthCheck(context.Background(), p, func() bool { return true }, time.Minute, 200*time.Millisecond, nil)
	if err != nil || rolledBack {
		t.Fatalf("rolledBack=%v err=%v", rolledBack, err)
	}
	if _, err := os.Stat(p.UpdateMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker still present: %v", err)
	}
}

func TestRolledBackVersionSkipped(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	p := testPaths(t)
	newConnDB(t, p, "a")
	if err := Prepare(p, "v1.0.0", "v9.0.0"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p.Bin, []byte("bad"), 0o755)
	os.WriteFile(p.Bin+".old", []byte("v1"), 0o755)
	if rolledBack, err := HealthCheck(context.Background(), p, func() bool { return false }, 10*time.Millisecond, 0, nil); err != nil || !rolledBack {
		t.Fatalf("rolledBack=%v err=%v", rolledBack, err)
	}

	version := "v9.0.0"
	downloads := 0
	bin := []byte("good")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bin" {
			downloads++
			w.Write(bin)
			return
		}
		a := signedAsset(t, priv, bin)
		a.URL = "http://" + r.Host + "/bin"
		json.NewEncoder(w).Encode(Manifest{Version: version, Rollout: 100,
			Assets: map[string]Asset{runtime.GOOS + "-" + runtime.GOARCH: a}})
	}))
	defer srv.Close()

	applied, err := check(context.Background(), srv.URL+"/m", "dev-1", p, pub)
	if err != nil || applied || downloads != 0 {
		t.Fatalf("rolled-back version reinstalled: applied=%v downloads=%d err=%v", applied, downloads, err)
	}
	version = "v9.0.1"
	applied, err = check(context.Background(), srv.URL+"/m", "dev-1", p, pub)
	if err != nil || !applied {
		t.Fatalf("newer version not applied: applied=%v err=%v", applied, err)
	}
	if _, err := os.Stat(p.UpdateSkip); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("skip file kept after a newer install: %v", err)
	}
}
