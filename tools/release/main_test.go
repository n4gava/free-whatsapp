package main

import (
	"crypto/ed25519"
	"strings"
	"testing"

	"freewhatsapp/agent/update"
)

func TestSignedManifestVerifies(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := signManifest(priv, "v0.1.0", "http://gw.test/", map[string][]byte{
		"linux-amd64":   []byte("bin"),
		"windows-arm64": []byte("exe"),
	})
	if m.Version != "v0.1.0" || m.Rollout != 100 {
		t.Fatalf("manifest = %+v", m)
	}
	a := m.Assets["linux-amd64"]
	if err := update.Verify(pub, []byte("bin"), a); err != nil {
		t.Fatal(err)
	}
	if a.URL != "http://gw.test/updates/files/freewhatsapp-agent-linux-amd64" {
		t.Fatalf("url = %s", a.URL)
	}
	if w := m.Assets["windows-arm64"]; !strings.HasSuffix(w.URL, "/updates/files/freewhatsapp-agent-windows-arm64.exe") {
		t.Fatalf("windows url = %s", w.URL)
	}
	if update.Verify(pub, []byte("tampered"), a) == nil {
		t.Fatal("tampered binary verified")
	}
}
