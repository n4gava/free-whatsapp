// Package protocol defines the wire format shared by the agent and the gateway.
package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

const Version = 1

type Envelope struct {
	ID           string          `json:"id,omitempty"`
	Type         string          `json:"type"`
	ConnectionID string          `json:"connection_id,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	Error        *Error          `json:"error,omitempty"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Envelope types.
const (
	TypeHello       = "hello"
	TypeHelloOK     = "hello_ok"
	TypeResponse    = "response"
	TypeAck         = "ack"
	TypeEvent       = "event"
	TypeSendText    = "send_text"
	TypeSendMedia   = "send_media"
	TypeCheckNumber = "check_number"
	TypeRevoke      = "revoke"
	TypeUpdateCheck = "update_check"
	TypeEnroll      = "enroll"
	TypeUploadURL   = "upload_url"
	TypePairCheck   = "pair_check"
)

// Event kinds.
const (
	KindMessageReceived  = "message.received"
	KindMessageSent      = "message.sent"
	KindMessageHistory   = "message.history"
	KindMessageStatus    = "message.status"
	KindConnectionStatus = "connection.status"
)

// Connection statuses.
const (
	StatusPendingInstall = "pending_install"
	StatusWaitingQR      = "waiting_qr"
	StatusConnected      = "connected"
	StatusOffline        = "offline"
	StatusLoggedOut      = "logged_out"
	StatusNumberMismatch = "number_mismatch"
	StatusRevoked        = "revoked"
)

// Error codes.
const (
	ErrCodeOffline           = "connection_offline"
	ErrCodeTimeout           = "agent_timeout"
	ErrCodeUnknownConnection = "unknown_connection"
	ErrCodeNotOnWhatsApp     = "not_on_whatsapp"
	ErrCodeBadRequest        = "bad_request"
	ErrCodeInternal          = "internal"
)

type Hello struct {
	Credential      string
	AgentVersion    string
	ProtocolVersion int
	OS, Arch        string
	Connections     []string
}

type HelloOK struct {
	DeviceID           string
	RevokedConnections []string
}

type SendText struct{ To, Text string }

// SendMedia.Kind is one of image|audio|video|document.
type SendMedia struct{ To, Kind, URL, Caption, FileName, MimeType string }

type SendResult struct {
	MessageID, JID string
	Timestamp      time.Time
}

type CheckNumber struct{ Phone string }

type CheckNumberResult struct {
	Exists bool
	JID    string
}

type Enroll struct{ Token string }

type EnrollResult struct{ ConnectionID string }

type UploadURL struct {
	ContentType string
	Size        int64
}

type UploadURLResult struct{ URL, ObjectKey string }

type PairCheck struct{ JID string }

type PairCheckResult struct{ OK bool }

// Event.Seq/Kind/Timestamp/Data; the Envelope.ID of an event is its event_id.
type Event struct {
	Seq       uint64
	Kind      string
	Timestamp time.Time
	Data      json.RawMessage
}

type Contact struct{ Phone, LID, PushName string }

type MediaRef struct {
	ObjectKey, URL, MimeType, FileName string
	Size                               int64
}

// MessageData.Message is the protojson of waE2E.Message.
type MessageData struct {
	MessageID       string
	From, To        Contact
	FromMe          bool
	QuotedMessageID string
	Message         json.RawMessage
	Media           *MediaRef
}

// StatusData.Status is delivered|read.
type StatusData struct {
	MessageIDs []string
	Status     string
	Chat       Contact
}

type ConnectionStatusData struct{ Status, JID, Reason string }

func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func NewRequest(typ, connectionID string, payload any) (Envelope, error) {
	e := Envelope{ID: NewID(), Type: typ, ConnectionID: connectionID}
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return Envelope{}, err
		}
		e.Payload = raw
	}
	return e, nil
}

// NewResponse marshals payload; a payload that cannot be marshaled becomes an internal error.
func NewResponse(req Envelope, payload any, err *Error) Envelope {
	e := Envelope{ID: req.ID, Type: TypeResponse, ConnectionID: req.ConnectionID, Error: err}
	if payload != nil {
		raw, merr := json.Marshal(payload)
		if merr != nil {
			e.Error = &Error{Code: ErrCodeInternal, Message: merr.Error()}
			return e
		}
		e.Payload = raw
	}
	return e
}

func (e Envelope) Decode(v any) error { return json.Unmarshal(e.Payload, v) }
