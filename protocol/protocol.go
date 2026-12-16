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
	Credential      string   `json:"credential"`
	AgentVersion    string   `json:"agent_version"`
	ProtocolVersion int      `json:"protocol_version"`
	OS              string   `json:"os"`
	Arch            string   `json:"arch"`
	Connections     []string `json:"connections"`
}

type HelloOK struct {
	DeviceID           string   `json:"device_id"`
	RevokedConnections []string `json:"revoked_connections,omitempty"`
}

type SendText struct {
	To   string `json:"to"`
	Text string `json:"text"`
}

// SendMedia.Kind is one of image|audio|video|document.
type SendMedia struct {
	To       string `json:"to"`
	Kind     string `json:"kind"`
	URL      string `json:"url"`
	Caption  string `json:"caption,omitempty"`
	FileName string `json:"file_name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
}

type SendResult struct {
	MessageID string    `json:"message_id"`
	JID       string    `json:"jid"`
	Timestamp time.Time `json:"timestamp"`
}

type CheckNumber struct {
	Phone string `json:"phone"`
}

type CheckNumberResult struct {
	Exists bool   `json:"exists"`
	JID    string `json:"jid,omitempty"`
}

type Enroll struct {
	Token string `json:"token"`
}

type EnrollResult struct {
	ConnectionID string `json:"connection_id"`
}

type UploadURL struct {
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type UploadURLResult struct {
	URL       string `json:"url"`
	ObjectKey string `json:"object_key"`
}

type PairCheck struct {
	JID string `json:"jid"`
}

type PairCheckResult struct {
	OK bool `json:"ok"`
}

// Event: the Envelope.ID of an event is its event_id.
type Event struct {
	Seq       uint64          `json:"seq"`
	Kind      string          `json:"kind"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

type Contact struct {
	Phone    string `json:"phone,omitempty"`
	LID      string `json:"lid,omitempty"`
	PushName string `json:"push_name,omitempty"`
}

type MediaRef struct {
	ObjectKey string `json:"object_key"`
	URL       string `json:"url,omitempty"`
	MimeType  string `json:"mime_type"`
	FileName  string `json:"file_name,omitempty"`
	Size      int64  `json:"size"`
}

// MessageData.Message is the protojson of waE2E.Message.
type MessageData struct {
	MessageID       string          `json:"message_id"`
	From            Contact         `json:"from"`
	To              Contact         `json:"to"`
	FromMe          bool            `json:"from_me"`
	QuotedMessageID string          `json:"quoted_message_id,omitempty"`
	Message         json.RawMessage `json:"message"`
	Media           *MediaRef       `json:"media,omitempty"`
}

// StatusData.Status is delivered|read.
type StatusData struct {
	MessageIDs []string `json:"message_ids"`
	Status     string   `json:"status"`
	Chat       Contact  `json:"chat"`
}

type ConnectionStatusData struct {
	Status string `json:"status"`
	JID    string `json:"jid,omitempty"`
	Reason string `json:"reason,omitempty"`
}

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
