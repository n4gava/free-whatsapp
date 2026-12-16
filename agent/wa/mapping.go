// Package wa runs one whatsmeow client per connection and maps its events to protocol events.
package wa

import (
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/encoding/protojson"

	"freewhatsapp/protocol"
)

const historyWindow = 30 * 24 * time.Hour

// Ignored reports chats outside v1's scope: groups, broadcast/status and newsletters.
func Ignored(chat types.JID) bool {
	switch chat.Server {
	case types.GroupServer, types.BroadcastServer, types.NewsletterServer:
		return true
	}
	return false
}

// MessageData maps a message; contact resolves a JID, and the empty JID stands for the
// session's own account (the event does not carry it for received messages).
func MessageData(evt *events.Message, contact func(types.JID) protocol.Contact) (protocol.MessageData, error) {
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(evt.Message)
	if err != nil {
		return protocol.MessageData{}, err
	}
	peer, me := contact(evt.Info.Chat), contact(types.EmptyJID)
	md := protocol.MessageData{
		MessageID:       evt.Info.ID,
		From:            peer,
		To:              me,
		FromMe:          evt.Info.IsFromMe,
		QuotedMessageID: quotedID(evt.Message),
		Message:         raw,
	}
	if md.FromMe {
		md.From, md.To = me, peer
	}
	return md, nil
}

func quotedID(m *waE2E.Message) string {
	// Getters are nil-safe, so typed-nil sub-messages just yield "".
	for _, sub := range []interface{ GetContextInfo() *waE2E.ContextInfo }{
		m.GetExtendedTextMessage(), m.GetImageMessage(), m.GetVideoMessage(),
		m.GetAudioMessage(), m.GetDocumentMessage(), m.GetStickerMessage(),
	} {
		if id := sub.GetContextInfo().GetStanzaID(); id != "" {
			return id
		}
	}
	return ""
}

func MessageKind(evt *events.Message, history bool) string {
	switch {
	case history:
		return protocol.KindMessageHistory
	case evt.Info.IsFromMe:
		return protocol.KindMessageSent
	default:
		return protocol.KindMessageReceived
	}
}

// StatusData maps delivered and read receipts; any other receipt type returns false.
func StatusData(evt *events.Receipt, contact func(types.JID) protocol.Contact) (protocol.StatusData, bool) {
	var status string
	switch evt.Type {
	case types.ReceiptTypeDelivered:
		status = "delivered"
	case types.ReceiptTypeRead:
		status = "read"
	default:
		return protocol.StatusData{}, false
	}
	return protocol.StatusData{MessageIDs: evt.MessageIDs, Status: status, Chat: contact(evt.Chat)}, true
}

func WithinHistoryWindow(ts, now time.Time) bool { return now.Sub(ts) <= historyWindow }
