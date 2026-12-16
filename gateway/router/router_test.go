package router

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"freewhatsapp/internal/testenv"
	"freewhatsapp/protocol"

	"github.com/redis/go-redis/v9"
)

// fakeLocal answers Call with Payload "pong" for the devices it holds and records kicks.
type fakeLocal struct {
	devices map[string]bool
	mu      sync.Mutex
	kicked  map[string]bool
}

func (f *fakeLocal) Has(id string) bool { return f.devices[id] }

func (f *fakeLocal) Call(_ context.Context, id string, req protocol.Envelope) (protocol.Envelope, error) {
	if !f.devices[id] {
		return protocol.Envelope{}, ErrOffline
	}
	return protocol.NewResponse(req, "pong", nil), nil
}

func (f *fakeLocal) Send(string, protocol.Envelope) error { return nil }

func (f *fakeLocal) Kick(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kicked == nil {
		f.kicked = map[string]bool{}
	}
	f.kicked[id] = true
}

func (f *fakeLocal) wasKicked(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kicked[id]
}

func ctxWithTimeout(d time.Duration) context.Context {
	c, cancel := context.WithTimeout(context.Background(), d)
	time.AfterFunc(d, cancel)
	return c
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not met within 5s")
}

// pair starts two routers on one isolated Redis DB and waits until both are subscribed.
func pair(t *testing.T, l1, l2 Local) (*Router, *Router) {
	ctx := t.Context()
	addr, db := testenv.RedisDB(t)
	client := func() *redis.Client {
		c := redis.NewClient(&redis.Options{Addr: addr, DB: db})
		t.Cleanup(func() { c.Close() })
		return c
	}
	r1, r2 := New(client(), "i1"), New(client(), "i2")
	r1.SetLocal(l1)
	r2.SetLocal(l2)
	go r1.Run(ctx)
	go r2.Run(ctx)
	waitFor(t, func() bool {
		n, _ := r1.rdb.PubSubNumSub(ctx, r1.instanceChan("i1"), r1.instanceChan("i2")).Result()
		return n[r1.instanceChan("i1")] == 1 && n[r1.instanceChan("i2")] == 1
	})
	return r1, r2
}

func TestForwardsCallToOwningInstance(t *testing.T) {
	ctx := t.Context()
	l2 := &fakeLocal{devices: map[string]bool{"dev1": true}}
	r1, r2 := pair(t, &fakeLocal{}, l2)
	if err := r2.Online(ctx, "dev1"); err != nil {
		t.Fatal(err)
	}
	req, _ := protocol.NewRequest(protocol.TypeCheckNumber, "c1", protocol.CheckNumber{Phone: "1"})
	resp, err := r1.Call(ctxWithTimeout(5*time.Second), "dev1", req)
	if err != nil || string(resp.Payload) != `"pong"` || resp.ID != req.ID {
		t.Fatal(resp, err)
	}
	if _, err := r1.Call(ctx, "nobody", req); !errors.Is(err, ErrOffline) {
		t.Fatal(err)
	}
	// i2 claims dev2 but its agent is gone: the remote connection_offline reply maps to ErrOffline.
	_ = r2.Online(ctx, "dev2")
	if _, err := r1.Call(ctxWithTimeout(5*time.Second), "dev2", req); !errors.Is(err, ErrOffline) {
		t.Fatal(err)
	}
}

func TestNewestConnectionWins(t *testing.T) {
	// dev1 online at i1, then reconnects at i2 → i1 receives Kick, i1.Refresh returns false, i1.Offline does not delete i2's claim
	ctx := t.Context()
	l1 := &fakeLocal{devices: map[string]bool{"dev1": true}}
	r1, r2 := pair(t, l1, &fakeLocal{devices: map[string]bool{"dev1": true}})
	if err := r1.Online(ctx, "dev1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := r1.Refresh(ctx, "dev1"); !ok || err != nil {
		t.Fatal("owner could not refresh", err)
	}
	if err := r2.Online(ctx, "dev1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return l1.wasKicked("dev1") })
	if ok, _ := r1.Refresh(ctx, "dev1"); ok {
		t.Fatal("old owner refreshed")
	}
	_ = r1.Offline(ctx, "dev1")
	if on, _ := r1.IsOnline(ctx, "dev1"); !on {
		t.Fatal("old owner deleted new claim")
	}
	_ = r2.Offline(ctx, "dev1")
	if on, _ := r1.IsOnline(ctx, "dev1"); on {
		t.Fatal("owner could not go offline")
	}
}
