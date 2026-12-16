package conns

import (
	"context"
	"strings"
	"testing"

	"freewhatsapp/gateway/store"
	"freewhatsapp/internal/testenv"
	"freewhatsapp/protocol"
)

var ctx = context.Background()

type sent struct {
	deviceID string
	env      protocol.Envelope
}

type fakeSender struct{ got []sent }

func (f *fakeSender) Send(_ context.Context, deviceID string, env protocol.Envelope) error {
	f.got = append(f.got, sent{deviceID, env})
	return nil
}

type fakeNotifier struct{ statuses []string }

func (f *fakeNotifier) ConnectionStatus(_ context.Context, _ store.Connection, status string) error {
	f.statuses = append(f.statuses, status)
	return nil
}

func TestRevokeSendsToDevice(t *testing.T) {
	st, err := store.Open(ctx, testenv.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	snd, nt := &fakeSender{}, &fakeNotifier{}
	s := &Service{Store: st, Router: snd, Notify: nt, PublicURL: "https://gw.example"}
	acc, _, _ := st.CreateAccount(ctx, "A", "")
	c, url, err := s.Create(ctx, acc.ID, "Loja")
	if err != nil || !strings.HasPrefix(url, "https://gw.example/i/") {
		t.Fatal(url, err)
	}
	dev, _, _, err := st.EnrollNewDevice(ctx, strings.TrimPrefix(url, "https://gw.example/i/"), "linux", "amd64", "v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, acc.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	if len(snd.got) != 1 || snd.got[0].deviceID != dev || snd.got[0].env.Type != protocol.TypeRevoke || snd.got[0].env.ConnectionID != c.ID {
		t.Fatal(snd.got)
	}
	if got, _ := st.ConnectionByID(ctx, c.ID); got.Status != protocol.StatusRevoked {
		t.Fatal(got.Status)
	}
	if len(nt.statuses) != 1 || nt.statuses[0] != protocol.StatusRevoked {
		t.Fatal(nt.statuses)
	}
}

func TestReissue(t *testing.T) {
	st, err := store.Open(ctx, testenv.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	snd, nt := &fakeSender{}, &fakeNotifier{}
	s := &Service{Store: st, Router: snd, Notify: nt, PublicURL: "https://gw.example"}
	acc, _, _ := st.CreateAccount(ctx, "A", "")
	c, url, _ := s.Create(ctx, acc.ID, "Loja")
	if _, _, _, err := st.EnrollNewDevice(ctx, strings.TrimPrefix(url, "https://gw.example/i/"), "linux", "amd64", "v0.1.0"); err != nil {
		t.Fatal(err)
	}
	url2, err := s.Reissue(ctx, acc.ID, c.ID)
	if err != nil || url2 == url || !strings.HasPrefix(url2, "https://gw.example/i/") {
		t.Fatal(url2, err)
	}
	if len(snd.got) != 1 || snd.got[0].env.Type != protocol.TypeRevoke {
		t.Fatal(snd.got)
	}
	if len(nt.statuses) != 1 || nt.statuses[0] != protocol.StatusPendingInstall {
		t.Fatal(nt.statuses)
	}
}
