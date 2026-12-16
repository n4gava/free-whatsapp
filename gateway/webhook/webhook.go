// Package webhook delivers signed gateway events to the account's CRM URL via asynq.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hibiken/asynq"

	"freewhatsapp/gateway/store"
)

const (
	SignatureHeader = "X-FreeWhatsapp-Signature"
	TaskDeliver     = "webhook:deliver"
	MaxRetry        = 32
)

type Body struct {
	ID           string          `json:"id"`
	Event        string          `json:"event"`
	ConnectionID string          `json:"connection_id"`
	Seq          uint64          `json:"seq"`
	Timestamp    time.Time       `json:"timestamp"`
	Data         json.RawMessage `json:"data"`
}

type taskPayload struct {
	AccountID string `json:"account_id"`
	Body      Body   `json:"body"`
}

func Sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// RetryDelay is min(10s*2^n, 1h); over MaxRetry attempts it sums to ~24h.
func RetryDelay(n int, _ error, _ *asynq.Task) time.Duration {
	if n >= 10 { // 10s*2^9 = 85m > 1h already
		return time.Hour
	}
	return min(10*time.Second<<n, time.Hour)
}

type Enqueuer struct{ c *asynq.Client }

func NewEnqueuer(c *asynq.Client) *Enqueuer { return &Enqueuer{c: c} }

func (e *Enqueuer) Enqueue(ctx context.Context, accountID string, b Body) error {
	payload, err := json.Marshal(taskPayload{AccountID: accountID, Body: b})
	if err != nil {
		return err
	}
	_, err = e.c.EnqueueContext(ctx, asynq.NewTask(TaskDeliver, payload),
		asynq.MaxRetry(MaxRetry), asynq.Timeout(15*time.Second), asynq.TaskID(b.ID))
	if errors.Is(err, asynq.ErrTaskIDConflict) {
		return nil
	}
	return err
}

type AccountLookup interface {
	GetAccount(ctx context.Context, id string) (store.Account, error)
}

type handler struct {
	accounts AccountLookup
	httpc    *http.Client
}

func NewHandler(accounts AccountLookup, httpc *http.Client) asynq.Handler {
	return &handler{accounts: accounts, httpc: httpc}
}

func (h *handler) ProcessTask(ctx context.Context, t *asynq.Task) error {
	var p taskPayload
	if err := json.Unmarshal(t.Payload(), &p); err != nil {
		return fmt.Errorf("bad payload: %w: %w", err, asynq.SkipRetry)
	}
	acc, err := h.accounts.GetAccount(ctx, p.AccountID) // current URL/secret, not enqueue-time
	if err != nil {
		return err
	}
	if acc.WebhookURL == "" {
		return nil
	}
	body, err := json.Marshal(p.Body)
	if err != nil {
		return fmt.Errorf("%w: %w", err, asynq.SkipRetry)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, acc.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %w", err, asynq.SkipRetry)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(SignatureHeader, Sign(acc.WebhookSecret, body))
	resp, err := h.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("webhook returned %d", resp.StatusCode)
	}
	return nil
}
