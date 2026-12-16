package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"

	"freewhatsapp/gateway/store"
	"freewhatsapp/internal/testenv"
)

var ctx = context.Background()

type fakeAccounts struct{ a store.Account }

func (f *fakeAccounts) GetAccount(context.Context, string) (store.Account, error) { return f.a, nil }

func TestSignVerifies(t *testing.T) {
	sig := Sign("s3cret", []byte(`{"a":1}`))
	m := hmac.New(sha256.New, []byte("s3cret"))
	m.Write([]byte(`{"a":1}`))
	if sig != "sha256="+hex.EncodeToString(m.Sum(nil)) {
		t.Fatal(sig)
	}
}

func TestRetryDelayCoversADay(t *testing.T) {
	var total time.Duration
	for n := 0; n < MaxRetry; n++ {
		total += RetryDelay(n, nil, nil)
	}
	if total < 24*time.Hour || total > 26*time.Hour {
		t.Fatal(total)
	}
	if RetryDelay(20, nil, nil) != time.Hour {
		t.Fatal("cap")
	}
}

// Delivery uses the account's CURRENT URL and retries on 500.
func TestHandlerRetriesAndUsesCurrentURL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get(SignatureHeader) != Sign("sec", body) {
			t.Error("bad signature")
		}
		if hits.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
	}))
	defer srv.Close()
	acc := &fakeAccounts{a: store.Account{ID: "a1", WebhookURL: "http://127.0.0.1:1/dead", WebhookSecret: "sec"}}
	h := NewHandler(acc, srv.Client())
	payload, _ := json.Marshal(taskPayload{AccountID: "a1", Body: Body{ID: "e1", Event: "message.received"}})
	task := asynq.NewTask(TaskDeliver, payload)
	if err := h.ProcessTask(ctx, task); err == nil {
		t.Fatal("dead URL must error")
	}
	acc.a.WebhookURL = srv.URL // account changed URL while retry pending
	if err := h.ProcessTask(ctx, task); err == nil {
		t.Fatal("500 must error")
	}
	if err := h.ProcessTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatal(hits.Load())
	}
}

func TestEnqueueDedupesByBodyID(t *testing.T) {
	addr, db := testenv.RedisDB(t)
	opt := asynq.RedisClientOpt{Addr: addr, DB: db}
	c := asynq.NewClient(opt)
	defer c.Close()
	e := NewEnqueuer(c)
	b := Body{ID: "e1", Event: "message.received"}
	for i := 0; i < 2; i++ {
		if err := e.Enqueue(ctx, "a1", b); err != nil {
			t.Fatal(err)
		}
	}
	insp := asynq.NewInspector(opt)
	defer insp.Close()
	q, err := insp.GetQueueInfo("default")
	if err != nil {
		t.Fatal(err)
	}
	if q.Pending != 1 {
		t.Fatal(q.Pending)
	}
}
