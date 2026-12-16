package panel

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

// sessionKey is set by New; signSession/verifySession are package-level per the task contract.
var sessionKey []byte

func mac(payload string) []byte {
	h := hmac.New(sha256.New, sessionKey)
	h.Write([]byte(payload))
	return h.Sum(nil)
}

// signSession returns base64(userID|expiresUnix|HMAC-SHA256(userID|expiresUnix)).
func signSession(userID string, exp time.Time) string {
	p := userID + "|" + strconv.FormatInt(exp.Unix(), 10)
	return base64.RawURLEncoding.EncodeToString([]byte(p + "|" + string(mac(p))))
}

func verifySession(v string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil {
		return "", false
	}
	parts := strings.SplitN(string(raw), "|", 3) // the MAC is binary and may contain '|'
	if len(parts) != 3 {
		return "", false
	}
	p := parts[0] + "|" + parts[1]
	if !hmac.Equal([]byte(parts[2]), mac(p)) {
		return "", false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return "", false
	}
	return parts[0], true
}
