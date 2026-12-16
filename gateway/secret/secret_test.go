package secret

import (
	"bytes"
	"regexp"
	"testing"
)

func TestTokenShape(t *testing.T) {
	tok := NewToken()
	if !regexp.MustCompile(`^[a-z2-7]{32}$`).MatchString(tok) {
		t.Fatal(tok)
	}
	if bytes.Equal(Hash("a"), Hash("b")) || len(Hash("a")) != 32 {
		t.Fatal("hash")
	}
}
