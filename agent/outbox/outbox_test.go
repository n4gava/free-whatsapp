package outbox

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"freewhatsapp/protocol"
)

func seqOf(t *testing.T, e protocol.Envelope) uint64 {
	t.Helper()
	var ev protocol.Event
	if err := json.Unmarshal(e.Payload, &ev); err != nil {
		t.Fatal(err)
	}
	return ev.Seq
}

func TestOutboxSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outbox.db")
	o, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, c := range []string{"c1", "c1", "c2"} {
		e, err := o.Append(c, "message", map[string]int{"n": i})
		if err != nil {
			t.Fatal(err)
		}
		if e.Type != protocol.TypeEvent || e.ID == "" || e.ConnectionID != c {
			t.Fatalf("bad envelope %+v", e)
		}
		ids = append(ids, e.ID)
		want := map[int]uint64{0: 1, 1: 2, 2: 1}[i]
		if got := seqOf(t, e); got != want {
			t.Fatalf("append %d seq=%d want %d", i, got, want)
		}
	}
	o.Close()

	o, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	p, err := o.Pending(10)
	if err != nil || len(p) != 3 {
		t.Fatalf("pending %v %v", p, err)
	}
	for i := range p {
		if p[i].ID != ids[i] {
			t.Fatalf("order mismatch at %d", i)
		}
	}
	if err := o.Ack(ids[0]); err != nil {
		t.Fatal(err)
	}
	if p, _ = o.Pending(10); len(p) != 2 {
		t.Fatalf("after ack: %d", len(p))
	}
	e, err := o.Append("c1", "message", 1)
	if err != nil || seqOf(t, e) != 3 {
		t.Fatalf("seq after reopen: %v %v", e, err)
	}
	if err := o.DeleteConnection("c1"); err != nil {
		t.Fatal(err)
	}
	p, _ = o.Pending(10)
	if len(p) != 1 || p[0].ID != ids[2] {
		t.Fatalf("after delete: %+v", p)
	}
	e, _ = o.Append("c1", "message", 1)
	if seqOf(t, e) != 1 {
		t.Fatal("seq not reset by DeleteConnection")
	}
}

func TestConcurrentAppend(t *testing.T) {
	o, err := Open(filepath.Join(t.TempDir(), "outbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	const n = 50
	seqs := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := o.Append("c1", "message", i)
			if err != nil {
				t.Error(err)
				return
			}
			seqs[i] = int(seqOf(t, e))
		}()
	}
	wg.Wait()
	sort.Ints(seqs)
	for i, s := range seqs {
		if s != i+1 {
			t.Fatalf("seqs not 1..N: %v", seqs)
		}
	}
}
