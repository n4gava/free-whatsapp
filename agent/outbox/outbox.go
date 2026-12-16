// Package outbox is the agent's durable event queue: events are stored before
// sending and removed only when the gateway acks them.
package outbox

import (
	"database/sql"
	"encoding/json"
	"time"

	_ "modernc.org/sqlite"

	"freewhatsapp/protocol"
)

type Outbox struct{ db *sql.DB }

func Open(path string) (*Outbox, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	// One connection serializes Appends (several sessions emit concurrently).
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS seqs (connection_id TEXT PRIMARY KEY, seq INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS events (
  n INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  connection_id TEXT NOT NULL,
  envelope TEXT NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Outbox{db: db}, nil
}

func (o *Outbox) Close() error { return o.db.Close() }

// Append assigns the next per-connection seq and stores the event atomically.
func (o *Outbox) Append(connectionID, kind string, data any) (protocol.Envelope, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return protocol.Envelope{}, err
	}
	tx, err := o.db.Begin()
	if err != nil {
		return protocol.Envelope{}, err
	}
	defer tx.Rollback()
	var seq uint64
	if err := tx.QueryRow(`INSERT INTO seqs(connection_id, seq) VALUES(?, 1)
		ON CONFLICT(connection_id) DO UPDATE SET seq = seq + 1 RETURNING seq`, connectionID).Scan(&seq); err != nil {
		return protocol.Envelope{}, err
	}
	payload, err := json.Marshal(protocol.Event{Seq: seq, Kind: kind, Timestamp: time.Now().UTC(), Data: raw})
	if err != nil {
		return protocol.Envelope{}, err
	}
	env := protocol.Envelope{ID: protocol.NewID(), Type: protocol.TypeEvent, ConnectionID: connectionID, Payload: payload}
	b, err := json.Marshal(env)
	if err != nil {
		return protocol.Envelope{}, err
	}
	if _, err := tx.Exec(`INSERT INTO events(id, connection_id, envelope) VALUES(?, ?, ?)`, env.ID, connectionID, string(b)); err != nil {
		return protocol.Envelope{}, err
	}
	return env, tx.Commit()
}

// Pending returns up to limit unacked events in insertion order.
func (o *Outbox) Pending(limit int) ([]protocol.Envelope, error) {
	rows, err := o.db.Query(`SELECT envelope FROM events ORDER BY n LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.Envelope
	for rows.Next() {
		var s string
		var e protocol.Envelope
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(s), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (o *Outbox) Ack(eventID string) error {
	_, err := o.db.Exec(`DELETE FROM events WHERE id = ?`, eventID)
	return err
}

func (o *Outbox) DeleteConnection(connectionID string) error {
	tx, err := o.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM events WHERE connection_id = ?`, connectionID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM seqs WHERE connection_id = ?`, connectionID); err != nil {
		return err
	}
	return tx.Commit()
}
