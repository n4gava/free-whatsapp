package gateway

import (
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	env := map[string]string{
		"FW_DATABASE_URL": "db", "FW_REDIS_ADDR": "r", "FW_S3_ENDPOINT": "s3",
		"FW_S3_ACCESS_KEY": "a", "FW_S3_SECRET_KEY": "s",
	}
	get := func(k string) string { return env[k] }

	_, err := LoadConfig(get)
	if err == nil || !strings.Contains(err.Error(), "FW_SESSION_SECRET") {
		t.Fatalf("want FW_SESSION_SECRET error, got %v", err)
	}

	env["FW_SESSION_SECRET"] = "short"
	if _, err = LoadConfig(get); err == nil || !strings.Contains(err.Error(), "FW_SESSION_SECRET") {
		t.Fatalf("short secret must fail, got %v", err)
	}

	env["FW_SESSION_SECRET"] = strings.Repeat("x", 32)
	c, err := LoadConfig(get)
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":8080" || c.S3Bucket != "freewhatsapp" || c.InstanceID == "" || c.ReleasesDir != "dist" || c.PublicURL != "http://localhost:8080" {
		t.Fatalf("bad defaults: %+v", c)
	}
}
