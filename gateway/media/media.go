// Package media issues presigned S3/MinIO URLs so agents upload and read media directly.
package media

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"

	"freewhatsapp/protocol"
)

type Signer struct {
	c      *minio.Client
	bucket string
}

// New connects, creates the bucket if missing and sets a 1-day expiration rule.
func New(ctx context.Context, endpoint, accessKey, secretKey, bucket string, useSSL bool) (*Signer, error) {
	c, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, ""), Secure: useSSL})
	if err != nil {
		return nil, err
	}
	ok, err := c.BucketExists(ctx, bucket)
	if err != nil {
		return nil, err
	}
	if !ok {
		if err := c.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
			// lost a creation race: fine if it exists now
			if ok2, e2 := c.BucketExists(ctx, bucket); e2 != nil || !ok2 {
				return nil, err
			}
		}
	}
	lc := lifecycle.NewConfiguration()
	lc.Rules = []lifecycle.Rule{{ID: "expire-1d", Status: "Enabled", Expiration: lifecycle.Expiration{Days: 1}}}
	if err := c.SetBucketLifecycle(ctx, bucket, lc); err != nil {
		return nil, err
	}
	return &Signer{c: c, bucket: bucket}, nil
}

// PresignPut returns a 15-minute upload URL for a new object under connectionID/.
func (s *Signer) PresignPut(ctx context.Context, connectionID, contentType string) (string, string, error) {
	key := connectionID + "/" + protocol.NewID()
	u, err := s.c.PresignHeader(ctx, http.MethodPut, s.bucket, key, 15*time.Minute, url.Values{}, http.Header{"Content-Type": {contentType}})
	if err != nil {
		return "", "", err
	}
	return u.String(), key, nil
}

// PresignGet returns a 24-hour download URL.
func (s *Signer) PresignGet(ctx context.Context, objectKey string) (string, error) {
	u, err := s.c.PresignedGetObject(ctx, s.bucket, objectKey, 24*time.Hour, url.Values{})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}
