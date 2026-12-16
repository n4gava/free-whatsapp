package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRequestResponseRoundTrip(t *testing.T) {
	req, err := NewRequest(TypeSendText, "conn1", SendText{To: "5511999999999", Text: "oi"})
	if err != nil || req.ID == "" || req.Type != TypeSendText || req.ConnectionID != "conn1" {
		t.Fatal(req, err)
	}
	raw, _ := json.Marshal(req)
	var back Envelope
	_ = json.Unmarshal(raw, &back)
	var p SendText
	if err := back.Decode(&p); err != nil || p.Text != "oi" {
		t.Fatal(p, err)
	}
	resp := NewResponse(back, nil, &Error{Code: ErrCodeOffline, Message: "x"})
	if resp.ID != req.ID || resp.Type != TypeResponse || resp.Error.Code != ErrCodeOffline {
		t.Fatal(resp)
	}
}

func TestNewIDUnique(t *testing.T) {
	if a, b := NewID(), NewID(); a == b || len(a) != 32 {
		t.Fatal(a, b)
	}
}

func TestWireKeysSnakeCase(t *testing.T) {
	md := MessageData{MessageID: "m1", FromMe: true, Message: json.RawMessage(`{}`), Media: &MediaRef{ObjectKey: "k", URL: "http://x"}}
	raw, _ := json.Marshal(md)
	ev, _ := json.Marshal(Event{Seq: 1, Kind: KindMessageSent, Data: raw})
	for _, k := range []string{`"message_id"`, `"from_me"`, `"media":{`, `"url"`} {
		if !strings.Contains(string(raw), k) {
			t.Error("missing", k, string(raw))
		}
	}
	for _, k := range []string{`"seq"`, `"kind"`, `"timestamp"`, `"data"`} {
		if !strings.Contains(string(ev), k) {
			t.Error("missing", k, string(ev))
		}
	}
}
