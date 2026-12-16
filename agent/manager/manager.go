// Package manager owns one WhatsApp session per connection folder: it adds new
// connections from tokens dropped in the inbox, routes gateway requests and
// wipes revoked connections.
package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"freewhatsapp/agent/link"
	"freewhatsapp/agent/outbox"
	"freewhatsapp/agent/paths"
	"freewhatsapp/agent/wa"
	"freewhatsapp/protocol"
)

type WA interface {
	Start(ctx context.Context) error
	Status() string
	SendText(context.Context, protocol.SendText) (protocol.SendResult, error)
	SendMedia(context.Context, protocol.SendMedia) (protocol.SendResult, error)
	CheckNumber(context.Context, protocol.CheckNumber) (protocol.CheckNumberResult, error)
	Logout(context.Context) error
	Close()
}

var _ WA = (*wa.Session)(nil)

// Opener builds a session for a connection folder (production: an adapter over wa.Open).
type Opener func(ctx context.Context, dir, connectionID string) (WA, error)

var (
	_ link.Handler = (*Manager)(nil)
	_ wa.Emitter   = (*Manager)(nil)
)

var tokenRe = regexp.MustCompile(`^[a-z2-7]{32}$`)

type Manager struct {
	p       paths.Paths
	ob      *outbox.Outbox
	gw      wa.Gateway
	open    Opener
	notify  func()
	onEmpty func()

	mu       sync.Mutex
	sessions map[string]WA
	onUpdate func()
}

func New(p paths.Paths, ob *outbox.Outbox, gw wa.Gateway, open Opener, notify func(), onEmpty func()) *Manager {
	return &Manager{p: p, ob: ob, gw: gw, open: open, notify: notify, onEmpty: onEmpty, sessions: map[string]WA{}}
}

func (m *Manager) SetUpdateTrigger(f func()) {
	m.mu.Lock()
	m.onUpdate = f
	m.mu.Unlock()
}

func safeID(id string) bool {
	return id != "" && id == filepath.Base(id) && !strings.HasPrefix(id, ".")
}

func (m *Manager) session(id string) WA {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (m *Manager) start(ctx context.Context, id string) error {
	s, err := m.open(ctx, m.p.Connection(id), id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.sessions[id] = s
	m.mu.Unlock()
	if err := s.Start(ctx); err != nil {
		return fmt.Errorf("start %s: %w", id, err)
	}
	return nil
}

// LoadAll opens every connection folder; one broken folder does not stop the others.
func (m *Manager) LoadAll(ctx context.Context) error {
	entries, err := os.ReadDir(m.p.ConnectionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			if err := m.start(ctx, e.Name()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) IDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Add enrolls the token with the gateway and starts the new connection.
func (m *Manager) Add(ctx context.Context, token string) (string, error) {
	req, err := protocol.NewRequest(protocol.TypeEnroll, "", protocol.Enroll{Token: token})
	if err != nil {
		return "", err
	}
	resp, err := m.gw.Call(ctx, req)
	if err != nil {
		return "", err
	}
	if resp.Error != nil {
		return "", resp.Error
	}
	var res protocol.EnrollResult
	if err := resp.Decode(&res); err != nil {
		return "", err
	}
	id := res.ConnectionID
	if !safeID(id) {
		return "", fmt.Errorf("invalid connection id %q", id)
	}
	if m.session(id) != nil {
		return id, nil
	}
	if err := os.MkdirAll(m.p.Connection(id), 0o700); err != nil {
		return "", err
	}
	if err := m.start(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// WatchInbox polls the inbox every 2s until ctx is done.
func (m *Manager) WatchInbox(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		m.scanInbox(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) scanInbox(ctx context.Context) {
	entries, _ := os.ReadDir(m.p.Inbox)
	for _, e := range entries {
		name := e.Name()
		if ctx.Err() != nil {
			return
		}
		if e.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".failed") {
			continue
		}
		file := filepath.Join(m.p.Inbox, name)
		if !tokenRe.MatchString(name) {
			_ = os.Rename(file, file+".failed")
			continue
		}
		if _, err := m.Add(ctx, name); err != nil {
			if ctx.Err() == nil {
				_ = os.Rename(file, file+".failed")
			}
			continue
		}
		_ = os.Remove(file)
	}
}

func (m *Manager) HandleRequest(ctx context.Context, env protocol.Envelope) protocol.Envelope {
	s := m.session(env.ConnectionID)
	if s == nil {
		return protocol.NewResponse(env, nil, &protocol.Error{Code: protocol.ErrCodeUnknownConnection, Message: "unknown connection " + env.ConnectionID})
	}
	var (
		out any
		err error
	)
	switch env.Type {
	case protocol.TypeSendText:
		var p protocol.SendText
		if err = env.Decode(&p); err == nil {
			out, err = s.SendText(ctx, p)
		} else {
			return badRequest(env, err)
		}
	case protocol.TypeSendMedia:
		var p protocol.SendMedia
		if err = env.Decode(&p); err == nil {
			out, err = s.SendMedia(ctx, p)
		} else {
			return badRequest(env, err)
		}
	case protocol.TypeCheckNumber:
		var p protocol.CheckNumber
		if err = env.Decode(&p); err == nil {
			out, err = s.CheckNumber(ctx, p)
		} else {
			return badRequest(env, err)
		}
	default:
		return protocol.NewResponse(env, nil, &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: "unsupported type " + env.Type})
	}
	if err != nil {
		var pe *protocol.Error
		if !errors.As(err, &pe) {
			pe = &protocol.Error{Code: protocol.ErrCodeInternal, Message: err.Error()}
		}
		return protocol.NewResponse(env, nil, pe)
	}
	return protocol.NewResponse(env, out, nil)
}

func badRequest(env protocol.Envelope, err error) protocol.Envelope {
	return protocol.NewResponse(env, nil, &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: err.Error()})
}

// HandleRevoked must return fast (link read loop): sessions leave the map now, cleanup is async.
func (m *Manager) HandleRevoked(ids []string) {
	// nil entry: folder on disk whose session never opened; it still gets wiped.
	gone := map[string]WA{}
	m.mu.Lock()
	for _, id := range ids {
		if !safeID(id) {
			continue
		}
		gone[id] = m.sessions[id]
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if len(gone) == 0 {
		return
	}
	go func() {
		for id, s := range gone {
			if s != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = s.Logout(ctx) // best effort: the phone may already have unlinked us
				cancel()
				s.Close() // before the wipe so late events cannot reappear in the outbox
			}
			_ = os.RemoveAll(m.p.Connection(id))
			_ = m.ob.DeleteConnection(id)
		}
		m.mu.Lock()
		empty := len(m.sessions) == 0
		m.mu.Unlock()
		if left, err := m.p.ConnectionIDs(); empty && err == nil && len(left) == 0 {
			m.onEmpty()
		}
	}()
}

// CloseAll closes every session and its store without wiping anything (update rollback).
func (m *Manager) CloseAll() {
	m.mu.Lock()
	all := m.sessions
	m.sessions = map[string]WA{}
	m.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}

func (m *Manager) HandleUpdateCheck() {
	m.mu.Lock()
	f := m.onUpdate
	m.mu.Unlock()
	if f != nil {
		go f()
	}
}

func (m *Manager) OnConnected() {
	m.mu.Lock()
	snap := make(map[string]WA, len(m.sessions))
	for id, s := range m.sessions {
		snap[id] = s
	}
	m.mu.Unlock()
	for id, s := range snap {
		if st := s.Status(); st != "" {
			m.Emit(id, protocol.KindConnectionStatus, protocol.ConnectionStatusData{Status: st})
		}
	}
}

func (m *Manager) Emit(connectionID, kind string, data any) {
	if _, err := m.ob.Append(connectionID, kind, data); err == nil {
		m.notify()
	}
}
