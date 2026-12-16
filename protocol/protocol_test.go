package protocol

import (
	"encoding/json"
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
