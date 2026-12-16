package wa

import (
	"errors"
	"testing"

	"freewhatsapp/protocol"
)

func TestDecidePair(t *testing.T) {
	for _, c := range []struct {
		name           string
		res            protocol.PairCheckResult
		err            error
		accept         bool
		status, reason string
	}{
		{"ok", protocol.PairCheckResult{OK: true}, nil, true, "", ""},
		{"mismatch", protocol.PairCheckResult{OK: false}, nil, false, protocol.StatusNumberMismatch, ""},
		{"unavailable", protocol.PairCheckResult{OK: true}, errors.New("not connected"), false, protocol.StatusLoggedOut, "pair_check_unavailable"},
	} {
		accept, status, reason := decidePair(c.res, c.err)
		if accept != c.accept || status != c.status || reason != c.reason {
			t.Errorf("%s: got %v %q %q", c.name, accept, status, reason)
		}
	}
}
