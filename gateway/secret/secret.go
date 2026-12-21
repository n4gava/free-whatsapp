// Package secret generates and hashes tokens and credentials.
package secret

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"strings"
)

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// NewToken returns a 32-char lowercase base32 token (20 random bytes).
func NewToken() string {
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random(20)))
}

// NewCredential returns 32 random bytes as unpadded base64url.
func NewCredential() string {
	return base64.RawURLEncoding.EncodeToString(random(32))
}

// Hash returns the SHA-256 of s.
func Hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}
