package media

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"freewhatsapp/internal/testenv"
)

func TestPutThenGet(t *testing.T) {
	ctx := context.Background()
	ep, ak, sk, bucket := testenv.MinIO(t)
	s, err := New(ctx, ep, ak, sk, bucket, false)
	if err != nil {
		t.Fatal(err)
	}
	url, key, err := s.PresignPut(ctx, "c1", "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "c1/") {
		t.Fatalf("key %q", key)
	}
	req, _ := http.NewRequest(http.MethodPut, url, strings.NewReader("abc"))
	req.Header.Set("Content-Type", "image/jpeg")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("put status %d", resp.StatusCode)
	}
	gu, err := s.PresignGet(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	gr, err := http.Get(gu)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Body.Close()
	b, _ := io.ReadAll(gr.Body)
	if gr.StatusCode != 200 || string(b) != "abc" {
		t.Fatalf("get %d %q", gr.StatusCode, b)
	}
}
