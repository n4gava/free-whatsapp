package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"

	"freewhatsapp/gateway/secret"
)

type Account struct {
	ID, Name, WebhookURL, WebhookSecret string
	CreatedAt                           time.Time
}

type User struct {
	ID, AccountID, Email string
	Superadmin           bool
}

const accountCols = `id::text, name, webhook_url, webhook_secret, created_at`

func scanAccount(r pgx.Row) (Account, error) {
	var a Account
	err := r.Scan(&a.ID, &a.Name, &a.WebhookURL, &a.WebhookSecret, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return a, err
}

func newAPIKey() string { return "fw_" + secret.NewCredential() }

func (s *Store) CreateAccount(ctx context.Context, name, webhookURL string) (Account, string, error) {
	key := newAPIKey()
	a, err := scanAccount(s.pool.QueryRow(ctx,
		`INSERT INTO accounts (name, api_key_hash, webhook_url, webhook_secret) VALUES ($1,$2,$3,$4) RETURNING `+accountCols,
		name, secret.Hash(key), webhookURL, secret.NewCredential()))
	return a, key, err
}

func (s *Store) AccountByAPIKey(ctx context.Context, apiKey string) (Account, error) {
	return scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts WHERE api_key_hash=$1`, secret.Hash(apiKey)))
}

func (s *Store) GetAccount(ctx context.Context, id string) (Account, error) {
	return scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts WHERE id=$1`, id))
}

func (s *Store) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+accountCols+` FROM accounts ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) exec(ctx context.Context, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

func (s *Store) UpdateWebhookURL(ctx context.Context, accountID, url string) error {
	return s.exec(ctx, `UPDATE accounts SET webhook_url=$2 WHERE id=$1`, accountID, url)
}

func (s *Store) RotateAPIKey(ctx context.Context, accountID string) (string, error) {
	key := newAPIKey()
	return key, s.exec(ctx, `UPDATE accounts SET api_key_hash=$2 WHERE id=$1`, accountID, secret.Hash(key))
}

func (s *Store) RotateWebhookSecret(ctx context.Context, accountID string) (string, error) {
	sec := secret.NewCredential()
	return sec, s.exec(ctx, `UPDATE accounts SET webhook_secret=$2 WHERE id=$1`, accountID, sec)
}

func (s *Store) CreateUser(ctx context.Context, accountID, email, password string, superadmin bool) (User, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	u := User{AccountID: accountID, Email: email, Superadmin: superadmin}
	err = s.pool.QueryRow(ctx,
		`INSERT INTO users (account_id, email, password_hash, superadmin) VALUES ($1,$2,$3,$4) RETURNING id::text`,
		accountID, email, h, superadmin).Scan(&u.ID)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		err = ErrEmailTaken
	}
	return u, err
}

func (s *Store) Authenticate(ctx context.Context, email, password string) (User, error) {
	var u User
	var h []byte
	err := s.pool.QueryRow(ctx, `SELECT id::text, account_id::text, email, superadmin, password_hash FROM users WHERE email=$1`, email).
		Scan(&u.ID, &u.AccountID, &u.Email, &u.Superadmin, &h)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	if bcrypt.CompareHashAndPassword(h, []byte(password)) != nil {
		return User{}, ErrNotFound
	}
	return u, nil
}

func (s *Store) GetUser(ctx context.Context, id string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `SELECT id::text, account_id::text, email, superadmin FROM users WHERE id=$1`, id).
		Scan(&u.ID, &u.AccountID, &u.Email, &u.Superadmin)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return u, err
}
