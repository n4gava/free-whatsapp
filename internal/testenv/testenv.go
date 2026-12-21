// Package testenv provides per-test isolated Postgres, Redis and MinIO resources
// from the local docker compose stack. Unreachable services fail the test.
package testenv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/redis/go-redis/v9"
)

func env(t *testing.T, k string) string {
	t.Helper()
	v := os.Getenv(k)
	if v == "" {
		t.Fatalf("%s not set (run via `make test`)", k)
	}
	return v
}

func suffix() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Postgres creates a fresh database and returns its DSN; it is dropped on cleanup.
func Postgres(t *testing.T) string {
	t.Helper()
	admin := env(t, "FW_TEST_DATABASE_URL")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("postgres unreachable: %v", err)
	}
	defer conn.Close(ctx)
	name := "fw_test_" + suffix()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// Redis claims a free DB (1..15) via a lock key in DB 0, so parallel test processes never share one.
// The DB is flushed on claim and on cleanup.
func Redis(t *testing.T) string {
	t.Helper()
	addr, _ := RedisDB(t)
	return addr
}

// RedisDB is Redis plus the number of the claimed DB (for clients that take addr and DB separately, e.g. asynq).
func RedisDB(t *testing.T) (string, int) {
	t.Helper()
	addr := env(t, "FW_TEST_REDIS_ADDR")
	ctx := context.Background()
	admin := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { admin.Close() })
	owner := suffix()
	for n := 1; n <= 15; n++ {
		key := fmt.Sprintf("fw:testlock:%d", n)
		ok, err := admin.SetNX(ctx, key, owner, 10*time.Minute).Result()
		if err != nil {
			t.Fatalf("redis unreachable: %v", err)
		}
		if !ok {
			continue
		}
		c := redis.NewClient(&redis.Options{Addr: addr, DB: n})
		if err := c.FlushDB(ctx).Err(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = c.FlushDB(ctx).Err()
			c.Close()
			if v, _ := admin.Get(ctx, key).Result(); v == owner {
				admin.Del(ctx, key)
			}
		})
		return addr, n
	}
	t.Fatal("no free redis test DB (1..15)")
	return "", 0
}

// MinIO creates a random bucket and returns connection details.
func MinIO(t *testing.T) (endpoint, access, secret, bucket string) {
	t.Helper()
	endpoint, access, secret = env(t, "FW_TEST_S3_ENDPOINT"), env(t, "FW_TEST_S3_ACCESS_KEY"), env(t, "FW_TEST_S3_SECRET_KEY")
	cl, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(access, secret, "")})
	if err != nil {
		t.Fatal(err)
	}
	bucket = "fw-test-" + suffix()
	if err := cl.MakeBucket(context.Background(), bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatalf("minio unreachable: %v", err)
	}
	return
}
