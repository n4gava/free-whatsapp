package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"freewhatsapp/gateway/secret"
)

const TokenTTL = 7 * 24 * time.Hour

type Device struct {
	ID, AgentVersion, OS, Arch string
	LastSeen                   time.Time
}

type Connection struct {
	ID, AccountID, DeviceID, Name, Status, JID string
	TokenExpiresAt, CreatedAt                  time.Time
}

const connCols = `id::text, account_id::text, coalesce(device_id::text,''), name, status, jid, token_expires_at, created_at`

func scanConn(r pgx.Row) (Connection, error) {
	var c Connection
	var exp *time.Time
	err := r.Scan(&c.ID, &c.AccountID, &c.DeviceID, &c.Name, &c.Status, &c.JID, &exp, &c.CreatedAt)
	if exp != nil {
		c.TokenExpiresAt = *exp
	}
	return c, mapErr(err)
}

func scanConns(rows pgx.Rows, err error) ([]Connection, error) {
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := scanConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, mapErr(rows.Err())
}

func (s *Store) CreateConnection(ctx context.Context, accountID, name string) (Connection, string, error) {
	tok := secret.NewToken()
	c, err := scanConn(s.pool.QueryRow(ctx,
		`INSERT INTO connections (account_id, name, status, token_hash, token_expires_at)
		 VALUES ($1,$2,'pending_install',$3, now() + $4::float8 * interval '1 second') RETURNING `+connCols,
		accountID, name, secret.Hash(tok), TokenTTL.Seconds()))
	return c, tok, err
}

func (s *Store) GetConnection(ctx context.Context, accountID, connID string) (Connection, error) {
	return scanConn(s.pool.QueryRow(ctx, `SELECT `+connCols+` FROM connections WHERE id=$1 AND account_id=$2`, connID, accountID))
}

func (s *Store) ConnectionByID(ctx context.Context, connID string) (Connection, error) {
	return scanConn(s.pool.QueryRow(ctx, `SELECT `+connCols+` FROM connections WHERE id=$1`, connID))
}

func (s *Store) ListConnections(ctx context.Context, accountID string) ([]Connection, error) {
	return scanConns(s.pool.Query(ctx, `SELECT `+connCols+` FROM connections WHERE account_id=$1 ORDER BY created_at`, accountID))
}

func (s *Store) ConnectionByToken(ctx context.Context, token string) (Connection, error) {
	c, err := scanConn(s.pool.QueryRow(ctx,
		`SELECT `+connCols+` FROM connections WHERE token_hash=$1 AND token_used_at IS NULL AND token_expires_at > now()`,
		secret.Hash(token)))
	if errors.Is(err, ErrNotFound) {
		err = ErrTokenInvalid
	}
	return c, err
}

// swap runs an UPDATE ... RETURNING on a connection row after reading its prior state, atomically.
func (s *Store) swap(ctx context.Context, accountID, connID, guard, set string, args ...any) (Connection, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Connection{}, err
	}
	defer tx.Rollback(ctx)
	old, err := scanConn(tx.QueryRow(ctx, `SELECT `+connCols+` FROM connections WHERE id=$1 AND account_id=$2`+guard+` FOR UPDATE`, connID, accountID))
	if err != nil {
		return Connection{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE connections SET `+set+` WHERE id=$1`, append([]any{connID}, args...)...); err != nil {
		return Connection{}, mapErr(err)
	}
	return old, tx.Commit(ctx)
}

func (s *Store) ReissueInstaller(ctx context.Context, accountID, connID string) (Connection, string, error) {
	tok := secret.NewToken()
	old, err := s.swap(ctx, accountID, connID, ` AND status <> 'revoked'`,
		`device_id=NULL, status='pending_install', token_hash=$2, token_used_at=NULL, token_expires_at=now() + $3::float8 * interval '1 second'`,
		secret.Hash(tok), TokenTTL.Seconds())
	return old, tok, err
}

func (s *Store) RevokeConnection(ctx context.Context, accountID, connID string) (Connection, error) {
	return s.swap(ctx, accountID, connID, ``, `device_id=NULL, status='revoked', token_hash=NULL, token_expires_at=NULL`)
}

// bind claims the token and attaches the connection to deviceID in one statement.
func bind(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, token, deviceID string) (Connection, error) {
	c, err := scanConn(q.QueryRow(ctx,
		`UPDATE connections SET device_id=$2, token_used_at=now(), status='waiting_qr'
		 WHERE token_hash=$1 AND token_used_at IS NULL AND token_expires_at > now() RETURNING `+connCols,
		secret.Hash(token), deviceID))
	if errors.Is(err, ErrNotFound) {
		err = ErrTokenInvalid
	}
	return c, err
}

func (s *Store) EnrollNewDevice(ctx context.Context, token, os, arch, version string) (string, string, Connection, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", Connection{}, err
	}
	defer tx.Rollback(ctx)
	cred := secret.NewCredential()
	var devID string
	if err := tx.QueryRow(ctx,
		`INSERT INTO devices (credential_hash, agent_version, os, arch, last_seen) VALUES ($1,$2,$3,$4,now()) RETURNING id::text`,
		secret.Hash(cred), version, os, arch).Scan(&devID); err != nil {
		return "", "", Connection{}, err
	}
	c, err := bind(ctx, tx, token, devID)
	if err != nil {
		return "", "", Connection{}, err
	}
	return devID, cred, c, tx.Commit(ctx)
}

func (s *Store) EnrollExistingDevice(ctx context.Context, deviceID, token string) (Connection, error) {
	if _, err := s.GetDevice(ctx, deviceID); err != nil {
		return Connection{}, err
	}
	return bind(ctx, s.pool, token, deviceID)
}

const deviceCols = `id::text, agent_version, os, arch, last_seen`

func scanDevice(r pgx.Row) (Device, error) {
	var d Device
	var ls *time.Time
	err := r.Scan(&d.ID, &d.AgentVersion, &d.OS, &d.Arch, &ls)
	if ls != nil {
		d.LastSeen = *ls
	}
	return d, mapErr(err)
}

func (s *Store) GetDevice(ctx context.Context, id string) (Device, error) {
	return scanDevice(s.pool.QueryRow(ctx, `SELECT `+deviceCols+` FROM devices WHERE id=$1`, id))
}

func (s *Store) DeviceByCredential(ctx context.Context, credential string) (Device, error) {
	return scanDevice(s.pool.QueryRow(ctx, `SELECT `+deviceCols+` FROM devices WHERE credential_hash=$1`, secret.Hash(credential)))
}

func (s *Store) TouchDevice(ctx context.Context, deviceID, version, os, arch string) error {
	return s.exec(ctx, `UPDATE devices SET agent_version=$2, os=$3, arch=$4, last_seen=now() WHERE id=$1`, deviceID, version, os, arch)
}

func (s *Store) DeviceConnections(ctx context.Context, deviceID string) ([]Connection, error) {
	return scanConns(s.pool.Query(ctx, `SELECT `+connCols+` FROM connections WHERE device_id=$1 ORDER BY created_at`, deviceID))
}

func (s *Store) SetConnectionStatus(ctx context.Context, connID, status string) error {
	return s.exec(ctx, `UPDATE connections SET status=$2 WHERE id=$1`, connID, status)
}

// jidUser strips the ":device" and "@server" parts.
func jidUser(jid string) string {
	u, _, _ := strings.Cut(jid, "@")
	u, _, _ = strings.Cut(u, ":")
	return u
}

// LockJID pins the connection to a phone number; false if another number is already locked.
func (s *Store) LockJID(ctx context.Context, connID, jid string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var cur string
	if err := tx.QueryRow(ctx, `SELECT jid FROM connections WHERE id=$1 FOR UPDATE`, connID).Scan(&cur); err != nil {
		return false, mapErr(err)
	}
	if cur != "" {
		return jidUser(cur) == jidUser(jid), nil
	}
	if _, err := tx.Exec(ctx, `UPDATE connections SET jid=$2 WHERE id=$1`, connID, jid); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *Store) MarkEventProcessed(ctx context.Context, eventID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO processed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING`, eventID)
	return tag.RowsAffected() == 1, err
}

// UnmarkEventProcessed undoes MarkEventProcessed when processing failed, so the agent's resend is handled.
func (s *Store) UnmarkEventProcessed(ctx context.Context, eventID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM processed_events WHERE event_id=$1`, eventID)
	return err
}

func (s *Store) PruneProcessedEvents(ctx context.Context, olderThan time.Duration) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM processed_events WHERE created_at < now() - $1::float8 * interval '1 second'`, olderThan.Seconds())
	return err
}
