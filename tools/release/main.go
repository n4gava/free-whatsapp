// Command release generates the update signing key and builds the signed agent release:
//
//	go run ./tools/release keygen -out keys
//	go run ./tools/release build -version v0.1.0 -gateway http://localhost:8080 -key keys/update.key -out dist
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"

	"freewhatsapp/agent/update"
)

var targets = []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64"}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: release keygen -out DIR | build -version vX.Y.Z -gateway URL -key FILE -out DIR")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ExitOnError)
		out := fs.String("out", "keys", "output directory")
		fs.Parse(os.Args[2:])
		err = keygen(*out)
	case "build":
		fs := flag.NewFlagSet("build", flag.ExitOnError)
		version := fs.String("version", "", "release version (semver, e.g. v0.1.0)")
		gateway := fs.String("gateway", "http://localhost:8080", "gateway base URL")
		key := fs.String("key", "keys/update.key", "ed25519 seed file (base64)")
		out := fs.String("out", "dist", "output directory")
		fs.Parse(os.Args[2:])
		err = build(*version, strings.TrimRight(*gateway, "/"), *key, *out)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func keygen(dir string) error {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// O_EXCL: overwriting the key would make every installed agent reject future updates.
	f, err := os.OpenFile(filepath.Join(dir, "update.key"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "update.pub"), []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644)
}

func assetName(target string) string {
	name := "freewhatsapp-agent-" + target
	if strings.HasPrefix(target, "windows-") {
		name += ".exe"
	}
	return name
}

// signManifest builds the update manifest; files is keyed "<goos>-<goarch>".
func signManifest(priv ed25519.PrivateKey, version, gateway string, files map[string][]byte) update.Manifest {
	gateway = strings.TrimRight(gateway, "/")
	m := update.Manifest{Version: version, Rollout: 100, Assets: map[string]update.Asset{}}
	for target, bin := range files {
		sum := sha256.Sum256(bin)
		m.Assets[target] = update.Asset{
			URL:    gateway + "/updates/files/" + assetName(target),
			SHA256: hex.EncodeToString(sum[:]),
			Sig:    base64.StdEncoding.EncodeToString(ed25519.Sign(priv, bin)),
		}
	}
	return m
}

func build(version, gateway, keyFile, out string) error {
	if !semver.IsValid(version) {
		return fmt.Errorf("-version %q is not a valid semver (e.g. v0.1.0)", version)
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		return err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("%s: not a base64 ed25519 seed", keyFile)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	ldflags := fmt.Sprintf("-s -w -X freewhatsapp/agent/update.Version=%s -X freewhatsapp/agent/update.PublicKeyB64=%s -X main.gatewayURL=%s", version, pub, gateway)
	files := map[string][]byte{}
	for _, t := range targets {
		goos, goarch, _ := strings.Cut(t, "-")
		dst := filepath.Join(out, assetName(t))
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", dst, "./agent/cmd/agent")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build %s: %w", t, err)
		}
		if files[t], err = os.ReadFile(dst); err != nil {
			return err
		}
		log.Printf("built %s", dst)
	}
	b, err := json.MarshalIndent(signManifest(priv, version, gateway, files), "", "  ")
	if err != nil {
		return err
	}
	// Written last: the gateway serves it as soon as it exists, so every binary must already be in place.
	tmp := filepath.Join(out, ".manifest.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(out, "manifest.json"))
}
