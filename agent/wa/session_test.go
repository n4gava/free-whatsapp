package wa

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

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

type recEmitter struct {
	mu    sync.Mutex
	kinds []string
}

func (e *recEmitter) Emit(_, kind string, _ any) {
	e.mu.Lock()
	e.kinds = append(e.kinds, kind)
	e.mu.Unlock()
}

type recQR struct{ shown, statuses int }

func (q *recQR) ShowQR(string, string)    { q.shown++ }
func (q *recQR) SetStatus(string, string) { q.statuses++ }

// newTestSession builds an unconnected session over a temp store (no network).
func newTestSession(t *testing.T, em Emitter, qr QRSink) *Session {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "wa.db") + "?_pragma=foreign_keys(1)"
	c, err := sqlstore.New(context.Background(), "sqlite", dsn, waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{id: "c1", em: em, qr: qr, container: c, ctx: context.Background()}
	s.newClient(c.NewDevice())
	return s
}

func TestClosedSessionStaysDead(t *testing.T) {
	em, qr := &recEmitter{}, &recQR{}
	s := newTestSession(t, em, qr)
	cli := s.client()
	s.Close()

	s.setStatus(protocol.StatusLoggedOut, "", "x")
	s.emit(protocol.KindMessageReceived, protocol.MessageData{MessageID: "m1"})
	s.reopen(cli) // as after a LoggedOut event racing the revoke
	if len(em.kinds) != 0 || qr.statuses != 0 {
		t.Fatalf("emitted after Close: %v, qr statuses %d", em.kinds, qr.statuses)
	}
	if s.client() != cli {
		t.Fatal("closed session reopened with a new client")
	}
}

func TestReceivedMediaSizeCap(t *testing.T) {
	small := &waE2E.ImageMessage{FileLength: proto.Uint64(maxReceiveMedia)}
	big := &waE2E.DocumentMessage{FileLength: proto.Uint64(maxReceiveMedia + 1)}
	if mediaTooLarge(small) || !mediaTooLarge(big) {
		t.Fatal("cap not at 100 MB")
	}
}
