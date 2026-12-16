package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"freewhatsapp/internal/testenv"
)

func TestAccountsAndUsers(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testenv.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	acc, key, err := s.CreateAccount(ctx, "Datacrazy", "http://crm/hook")
	if err != nil || !strings.HasPrefix(key, "fw_") || acc.WebhookSecret == "" {
		t.Fatal(acc, err)
	}
	got, err := s.AccountByAPIKey(ctx, key)
	if err != nil || got.ID != acc.ID {
		t.Fatal(got, err)
	}
	if _, err := s.AccountByAPIKey(ctx, "fw_wrong"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	newKey, _ := s.RotateAPIKey(ctx, acc.ID)
	if _, err := s.AccountByAPIKey(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatal("old key still valid")
	}
	if _, err := s.AccountByAPIKey(ctx, newKey); err != nil {
		t.Fatal(err)
	}
	u, _ := s.CreateUser(ctx, acc.ID, "a@b.c", "s3nha-forte", false)
	if _, err := s.CreateUser(ctx, acc.ID, "a@b.c", "x", false); !errors.Is(err, ErrEmailTaken) {
		t.Fatal(err)
	}
	if au, err := s.Authenticate(ctx, "a@b.c", "s3nha-forte"); err != nil || au.ID != u.ID {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, "a@b.c", "errada"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
