// Package conns creates, reissues and revokes connections; shared by the API and the panel.
package conns

import (
	"context"
	"log"

	"freewhatsapp/gateway/store"
	"freewhatsapp/protocol"
)

type Sender interface {
	Send(ctx context.Context, deviceID string, env protocol.Envelope) error
}

type Notifier interface {
	ConnectionStatus(ctx context.Context, conn store.Connection, status string) error
}

type Service struct {
	Store     *store.Store
	Router    Sender
	Notify    Notifier
	PublicURL string
}

func (s *Service) installerURL(token string) string { return s.PublicURL + "/i/" + token }

func (s *Service) Create(ctx context.Context, accountID, name string) (store.Connection, string, error) {
	c, tok, err := s.Store.CreateConnection(ctx, accountID, name)
	if err != nil {
		return store.Connection{}, "", err
	}
	return c, s.installerURL(tok), nil
}

// Reissue detaches the connection from its device and returns a new installer URL.
func (s *Service) Reissue(ctx context.Context, accountID, connID string) (string, error) {
	old, tok, err := s.Store.ReissueInstaller(ctx, accountID, connID)
	if err != nil {
		return "", err
	}
	s.revokeOnDevice(ctx, old)
	if err := s.Notify.ConnectionStatus(ctx, old, protocol.StatusPendingInstall); err != nil {
		return "", err
	}
	return s.installerURL(tok), nil
}

func (s *Service) Revoke(ctx context.Context, accountID, connID string) error {
	old, err := s.Store.RevokeConnection(ctx, accountID, connID)
	if err != nil {
		return err
	}
	s.revokeOnDevice(ctx, old)
	return s.Notify.ConnectionStatus(ctx, old, protocol.StatusRevoked)
}

// revokeOnDevice is best-effort: an offline agent learns it from hello_ok.revoked_connections.
func (s *Service) revokeOnDevice(ctx context.Context, old store.Connection) {
	if old.DeviceID == "" {
		return
	}
	env := protocol.Envelope{ID: protocol.NewID(), Type: protocol.TypeRevoke, ConnectionID: old.ID}
	if err := s.Router.Send(ctx, old.DeviceID, env); err != nil {
		log.Printf("conns: revoke %s on device %s: %v", old.ID, old.DeviceID, err)
	}
}
