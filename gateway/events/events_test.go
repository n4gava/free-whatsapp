package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hibiken/asynq"

	"freewhatsapp/gateway/media"
	"freewhatsapp/gateway/store"
	"freewhatsapp/gateway/webhook"
	"freewhatsapp/internal/testenv"
	"freewhatsapp/protocol"
)

var ctx = context.Background()

type env struct {
	st       *store.Store
	insp     *asynq.Inspector
	p        *Processor
	online   bool
	endpoint string
	acc      store.Account
}

func setup(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(ctx, testenv.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	addr, db := testenv.RedisDB(t)
	opt := asynq.RedisClientOpt{Addr: addr, DB: db}
	c := asynq.NewClient(opt)
	t.Cleanup(func() { c.Close() })
	insp := asynq.NewInspector(opt)
	t.Cleanup(func() { insp.Close() })
	ep, ak, sk, bucket := testenv.MinIO(t)
	signer, err := media.New(ctx, ep, ak, sk, bucket, false)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, insp: insp, endpoint: ep}
	e.p = New(st, webhook.NewEnqueuer(c), signer, func(context.Context, string) (bool, error) { return e.online, nil }, c)
	e.acc, _, err = st.CreateAccount(ctx, "A", "http://crm.example/hook")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// device enrolls a new device with a fresh connection of e.acc.
func (e *env) device(t *testing.T) (string, store.Connection) {
	t.Helper()
	_, tok, err := e.st.CreateConnection(ctx, e.acc.ID, "Loja")
	if err != nil {
		t.Fatal(err)
	}
	dev, _, c, err := e.st.EnrollNewDevice(ctx, tok, "darwin", "arm64", "v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	return dev, c
}

func event(t *testing.T, id, connID, kind string, data any) protocol.Envelope {
	t.Helper()
	raw, _ := json.Marshal(data)
	payload, _ := json.Marshal(protocol.Event{Seq: 7, Kind: kind, Timestamp: time.Now(), Data: raw})
	return protocol.Envelope{ID: id, Type: protocol.TypeEvent, ConnectionID: connID, Payload: payload}
}

// tasks returns the pending webhook bodies.
func (e *env) tasks(t *testing.T) []webhook.Body {
	t.Helper()
	ts, err := e.insp.ListPendingTasks("default")
	if err != nil && !strings.Contains(err.Error(), "not found") {
		t.Fatal(err)
	}
	var out []webhook.Body
	for _, task := range ts {
		if task.Type != webhook.TaskDeliver {
			continue
		}
		var p struct {
			Body webhook.Body `json:"body"`
		}
		if err := json.Unmarshal(task.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.Body)
	}
	return out
}

func TestDuplicateEventEnqueuesOnce(t *testing.T) {
	e := setup(t)
	dev, c := e.device(t)
	ev := event(t, "e1", c.ID, protocol.KindMessageReceived, protocol.MessageData{MessageID: "m1"})
	for i := 0; i < 2; i++ {
		if err := e.p.HandleEvent(ctx, dev, ev); err != nil {
			t.Fatal(err)
		}
	}
	got := e.tasks(t)
	if len(got) != 1 || got[0].ID != "e1" || got[0].Seq != 7 || got[0].ConnectionID != c.ID || got[0].Event != protocol.KindMessageReceived {
		t.Fatal(got)
	}
	// webhook already delivered (task gone): a late resend must still not enqueue again
	if _, err := e.insp.DeleteAllPendingTasks("default"); err != nil {
		t.Fatal(err)
	}
	if err := e.p.HandleEvent(ctx, dev, ev); err != nil {
		t.Fatal(err)
	}
	if got := e.tasks(t); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestMediaURLInjected(t *testing.T) {
	e := setup(t)
	dev, c := e.device(t)
	own := event(t, "e1", c.ID, protocol.KindMessageReceived, protocol.MessageData{MessageID: "m1", Media: &protocol.MediaRef{ObjectKey: c.ID + "/x"}})
	foreign := event(t, "e2", c.ID, protocol.KindMessageReceived, protocol.MessageData{MessageID: "m2", Media: &protocol.MediaRef{ObjectKey: "other/x"}})
	for _, ev := range []protocol.Envelope{own, foreign} {
		if err := e.p.HandleEvent(ctx, dev, ev); err != nil {
			t.Fatal(err)
		}
	}
	urls := map[string]string{}
	for _, b := range e.tasks(t) {
		var d protocol.MessageData
		if err := json.Unmarshal(b.Data, &d); err != nil {
			t.Fatal(err)
		}
		urls[b.ID] = d.Media.URL
	}
	if !strings.HasPrefix(urls["e1"], "http://"+e.endpoint+"/") {
		t.Fatalf("own media url %q", urls["e1"])
	}
	if u, ok := urls["e2"]; !ok || u != "" {
		t.Fatalf("foreign object key must not be signed: %q %v", u, ok)
	}
}

func TestPairCheckMismatch(t *testing.T) {
	e := setup(t)
	dev, c := e.device(t)
	check := func(jid string) protocol.PairCheckResult {
		raw, _ := json.Marshal(protocol.PairCheck{JID: jid})
		resp := e.p.HandleAgentRequest(ctx, dev, protocol.Envelope{ID: protocol.NewID(), Type: protocol.TypePairCheck, ConnectionID: c.ID, Payload: raw})
		var r protocol.PairCheckResult
		if resp.Error != nil || resp.Decode(&r) != nil {
			t.Fatal(resp)
		}
		return r
	}
	if !check("5511999999999@s.whatsapp.net").OK {
		t.Fatal("first number rejected")
	}
	if check("5511888888888@s.whatsapp.net").OK {
		t.Fatal("other number accepted")
	}
	if got, _ := e.st.ConnectionByID(ctx, c.ID); got.Status != protocol.StatusNumberMismatch {
		t.Fatal(got.Status)
	}
}

func TestEventFromForeignConnectionRejected(t *testing.T) {
	e := setup(t)
	devX, _ := e.device(t)
	_, cy := e.device(t)
	ev := event(t, "e1", cy.ID, protocol.KindMessageReceived, protocol.MessageData{MessageID: "m1"})
	// acked and dropped: an error would make the agent resend it forever
	if err := e.p.HandleEvent(ctx, devX, ev); err != nil {
		t.Fatalf("foreign event not acked: %v", err)
	}
	if got := e.tasks(t); len(got) != 0 {
		t.Fatal(got)
	}
	raw, _ := json.Marshal(protocol.UploadURL{ContentType: "image/jpeg"})
	resp := e.p.HandleAgentRequest(ctx, devX, protocol.Envelope{ID: "r1", Type: protocol.TypeUploadURL, ConnectionID: cy.ID, Payload: raw})
	if resp.Error == nil || resp.Error.Code != protocol.ErrCodeUnknownConnection {
		t.Fatal(resp)
	}
}

func TestOfflineCheck(t *testing.T) {
	e := setup(t)
	dev, c := e.device(t)
	if err := e.st.SetConnectionStatus(ctx, c.ID, protocol.StatusConnected); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]string{"device_id": dev})
	task := asynq.NewTask(TaskOfflineCheck, payload)
	h := e.p.OfflineCheckHandler()

	e.online = true
	if err := h.ProcessTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.st.ConnectionByID(ctx, c.ID); got.Status != protocol.StatusConnected || len(e.tasks(t)) != 0 {
		t.Fatal("online device touched", got.Status)
	}

	e.online = false
	if err := h.ProcessTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.st.ConnectionByID(ctx, c.ID); got.Status != protocol.StatusOffline {
		t.Fatal(got.Status)
	}
	got := e.tasks(t)
	if len(got) != 1 || got[0].Event != protocol.KindConnectionStatus || got[0].Seq != 0 || !strings.Contains(string(got[0].Data), `"status":"offline"`) {
		t.Fatal(got)
	}
}

func TestDeviceDisconnectedSchedulesOfflineCheck(t *testing.T) {
	e := setup(t)
	e.p.DeviceDisconnected(ctx, "dev1")
	ts, err := e.insp.ListScheduledTasks("default")
	if err != nil || len(ts) != 1 || ts[0].Type != TaskOfflineCheck || string(ts[0].Payload) != `{"device_id":"dev1"}` {
		t.Fatal(ts, err)
	}
	if d := time.Until(ts[0].NextProcessAt); d < 110*time.Second || d > 2*time.Minute {
		t.Fatal(d)
	}
}
