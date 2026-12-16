package wa

import (
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"freewhatsapp/protocol"
)

func phoneContact(j types.JID) protocol.Contact { return protocol.Contact{Phone: j.User} }

func TestIgnoredChats(t *testing.T) {
	for s, want := range map[string]bool{
		"123@g.us": true, "status@broadcast": true, "x@newsletter": true,
		"5511999999999@s.whatsapp.net": false, "123@lid": false,
	} {
		j, err := types.ParseJID(s)
		if err != nil {
			t.Fatal(err)
		}
		if Ignored(j) != want {
			t.Error(s, "want", want)
		}
	}
}

func received(msg *waE2E.Message) *events.Message {
	peer := types.NewJID("5511999999999", types.DefaultUserServer)
	return &events.Message{
		Info:    types.MessageInfo{MessageSource: types.MessageSource{Chat: peer, Sender: peer}, ID: "M1"},
		Message: msg,
	}
}

func TestMessageDataText(t *testing.T) {
	evt := received(&waE2E.Message{Conversation: proto.String("oi")})
	if k := MessageKind(evt, false); k != protocol.KindMessageReceived {
		t.Fatal(k)
	}
	md, err := MessageData(evt, phoneContact)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md.Message), `"conversation":"oi"`) {
		t.Error(string(md.Message))
	}
	if md.From.Phone != "5511999999999" || md.MessageID != "M1" || md.FromMe {
		t.Error(md)
	}
}

func TestMessageDataQuoted(t *testing.T) {
	evt := received(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("re"), ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("Q1")},
	}})
	md, err := MessageData(evt, phoneContact)
	if err != nil || md.QuotedMessageID != "Q1" {
		t.Fatal(md, err)
	}
	// whatsmeow's .proto field names are camelCase, so proto names give "extendedTextMessage".
	if !strings.Contains(string(md.Message), `"extendedTextMessage"`) {
		t.Error("want proto field names:", string(md.Message))
	}
}

func TestKindFromMeAndHistory(t *testing.T) {
	evt := received(&waE2E.Message{Conversation: proto.String("x")})
	evt.Info.IsFromMe = true
	if k := MessageKind(evt, false); k != protocol.KindMessageSent {
		t.Error(k)
	}
	if k := MessageKind(evt, true); k != protocol.KindMessageHistory {
		t.Error(k)
	}
}

func TestStatusData(t *testing.T) {
	peer := types.NewJID("5511999999999", types.DefaultUserServer)
	r := &events.Receipt{MessageSource: types.MessageSource{Chat: peer}, MessageIDs: []string{"M1"}, Type: types.ReceiptTypeRead}
	sd, ok := StatusData(r, phoneContact)
	if !ok || sd.Status != "read" || sd.MessageIDs[0] != "M1" || sd.Chat.Phone != "5511999999999" {
		t.Fatal(sd, ok)
	}
	r.Type = types.ReceiptTypeRetry
	if _, ok := StatusData(r, phoneContact); ok {
		t.Error("retry receipt must be ignored")
	}
}

func TestHistoryWindow(t *testing.T) {
	now := time.Now()
	if !WithinHistoryWindow(now.Add(-29*24*time.Hour), now) {
		t.Error("29 days")
	}
	if WithinHistoryWindow(now.Add(-31*24*time.Hour), now) {
		t.Error("31 days")
	}
}
