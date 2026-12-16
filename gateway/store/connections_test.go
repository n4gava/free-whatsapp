package store

import (
	"context"
	"errors"
	"testing"

	"freewhatsapp/internal/testenv"
)

func TestEnrollLifecycle(t *testing.T) {
	ctx := context.Background()
	s, _ := Open(ctx, testenv.Postgres(t))
	acc, _, _ := s.CreateAccount(ctx, "A", "")
	c, tok, _ := s.CreateConnection(ctx, acc.ID, "Loja 1")
	if c.Status != "pending_install" {
		t.Fatal(c.Status)
	}
	devID, cred, ec, err := s.EnrollNewDevice(ctx, tok, "darwin", "arm64", "v0.1.0")
	if err != nil || ec.ID != c.ID || ec.Status != "waiting_qr" {
		t.Fatal(ec, err)
	}
	if _, _, _, err := s.EnrollNewDevice(ctx, tok, "darwin", "arm64", "v0.1.0"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatal("token reused")
	}
	if d, err := s.DeviceByCredential(ctx, cred); err != nil || d.ID != devID {
		t.Fatal(err)
	}
	// second connection on the same device
	c2, tok2, _ := s.CreateConnection(ctx, acc.ID, "Loja 2")
	if _, err := s.EnrollExistingDevice(ctx, devID, tok2); err != nil {
		t.Fatal(err)
	}
	if cs, _ := s.DeviceConnections(ctx, devID); len(cs) != 2 {
		t.Fatal(len(cs))
	}
	// number lock
	if ok, _ := s.LockJID(ctx, c.ID, "5511999999999:12@s.whatsapp.net"); !ok {
		t.Fatal("first lock")
	}
	if ok, _ := s.LockJID(ctx, c.ID, "5511999999999:3@s.whatsapp.net"); !ok {
		t.Fatal("same number other device")
	}
	if ok, _ := s.LockJID(ctx, c.ID, "5511888888888@s.whatsapp.net"); ok {
		t.Fatal("other number accepted")
	}
	// reissue detaches from device, keeps jid
	old, tok3, _ := s.ReissueInstaller(ctx, acc.ID, c.ID)
	if old.DeviceID != devID || tok3 == tok {
		t.Fatal(old)
	}
	if got, _ := s.ConnectionByID(ctx, c.ID); got.JID == "" || got.DeviceID != "" || got.Status != "pending_install" {
		t.Fatal(got)
	}
	if cs, _ := s.DeviceConnections(ctx, devID); len(cs) != 1 || cs[0].ID != c2.ID {
		t.Fatal(cs)
	}
	// revoke
	if _, err := s.RevokeConnection(ctx, acc.ID, c2.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ConnectionByID(ctx, c2.ID); got.Status != "revoked" || got.DeviceID != "" {
		t.Fatal(got)
	}
	// revoked is terminal: a late status report must not resurrect it
	_ = s.SetConnectionStatus(ctx, c2.ID, "connected")
	if got, _ := s.ConnectionByID(ctx, c2.ID); got.Status != "revoked" {
		t.Fatal("revoked overwritten:", got.Status)
	}
	// account scoping
	other, _, _ := s.CreateAccount(ctx, "B", "")
	if _, err := s.GetConnection(ctx, other.ID, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("cross-account read")
	}
	// invalid uuid maps to not found
	if _, err := s.GetConnection(ctx, acc.ID, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.ListConnections(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.DeviceConnections(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, _, err := s.ReissueInstaller(ctx, acc.ID, c2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("reissue on revoked", err)
	}
	if _, err := s.GetAccount(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestTokenExpiryAndDedupe(t *testing.T) {
	ctx := context.Background()
	s, _ := Open(ctx, testenv.Postgres(t))
	acc, _, _ := s.CreateAccount(ctx, "A", "")
	c, tok, _ := s.CreateConnection(ctx, acc.ID, "x")
	_, _ = s.pool.Exec(ctx, `UPDATE connections SET token_expires_at = now() - interval '1 second' WHERE id = $1`, c.ID)
	if _, err := s.ConnectionByToken(ctx, tok); !errors.Is(err, ErrTokenInvalid) {
		t.Fatal(err)
	}
	if p, err := s.EventProcessed(ctx, "e1"); err != nil || p {
		t.Fatal("processed before mark", p, err)
	}
	if f, _ := s.MarkEventProcessed(ctx, "e1"); !f {
		t.Fatal("first")
	}
	if p, err := s.EventProcessed(ctx, "e1"); err != nil || !p {
		t.Fatal("not processed after mark", p, err)
	}
	if f, _ := s.MarkEventProcessed(ctx, "e1"); f {
		t.Fatal("dup")
	}
}
