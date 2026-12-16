package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
)

type Config struct {
	Addr, PublicURL, DatabaseURL, RedisAddr string
	// S3Endpoint is also the host embedded in presigned URLs, so agent and CRM must be able to reach it.
	S3Endpoint, S3AccessKey, S3SecretKey, S3Bucket string
	S3SSL                                          bool
	SessionSecret                                  []byte
	ReleasesDir, InstanceID                        string
}

func LoadConfig(getenv func(string) string) (Config, error) {
	def := func(k, d string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return d
	}
	c := Config{
		Addr: def("FW_ADDR", ":8080"), PublicURL: def("FW_PUBLIC_URL", "http://localhost:8080"),
		DatabaseURL: getenv("FW_DATABASE_URL"), RedisAddr: getenv("FW_REDIS_ADDR"),
		S3Endpoint: getenv("FW_S3_ENDPOINT"), S3AccessKey: getenv("FW_S3_ACCESS_KEY"), S3SecretKey: getenv("FW_S3_SECRET_KEY"),
		S3Bucket: def("FW_S3_BUCKET", "freewhatsapp"), SessionSecret: []byte(getenv("FW_SESSION_SECRET")),
		ReleasesDir: def("FW_RELEASES_DIR", "dist"), InstanceID: getenv("FW_INSTANCE_ID"),
	}
	for _, r := range [][2]string{
		{"FW_DATABASE_URL", c.DatabaseURL}, {"FW_REDIS_ADDR", c.RedisAddr}, {"FW_S3_ENDPOINT", c.S3Endpoint},
		{"FW_S3_ACCESS_KEY", c.S3AccessKey}, {"FW_S3_SECRET_KEY", c.S3SecretKey},
	} {
		if r[1] == "" {
			return Config{}, fmt.Errorf("%s is required", r[0])
		}
	}
	if len(c.SessionSecret) < 32 {
		return Config{}, fmt.Errorf("FW_SESSION_SECRET is required and must be at least 32 bytes")
	}
	if v := getenv("FW_S3_SSL"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("FW_S3_SSL: %w", err)
		}
		c.S3SSL = b
	}
	if c.InstanceID == "" {
		h, _ := os.Hostname()
		b := make([]byte, 4)
		rand.Read(b)
		c.InstanceID = h + "-" + hex.EncodeToString(b)
	}
	return c, nil
}
