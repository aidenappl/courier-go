package courier

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Event is one webhook delivery: a delivery event and, when Courier still
// has it, the message it is about. Type is the event type (delivered,
// deferred, bounced, expired, failed, complained, ...).
type Event struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	CreatedAt time.Time      `json:"created_at"`
	Message   *MessageRecord `json:"message,omitempty"`
	Data      EventData      `json:"data"`
}

// WebhookTolerance is how far a signature's timestamp may be from now.
const WebhookTolerance = 5 * time.Minute

// SignatureHeader is the header Courier signs webhooks in.
const SignatureHeader = "Courier-Signature"

// Webhook verification errors.
var (
	ErrNoSignature      = errors.New("courier: webhook has no valid Courier-Signature")
	ErrBadSignature     = errors.New("courier: webhook signature doesn't match")
	ErrStaleSignature   = errors.New("courier: webhook timestamp is outside the tolerance")
	errMaxWebhookBody   = errors.New("courier: webhook body too large")
	maxWebhookBodyBytes = int64(1 << 20)
)

// VerifyWebhook checks a Courier-Signature header (t=<unix>,v1=<hex>) for
// body with the webhook's secret (the whsec_... shown when it was
// created): an HMAC-SHA256 of "<t>.<body>", with t within
// WebhookTolerance of now. For frameworks with their own request
// handling; WebhookHandler does it for net/http.
func VerifyWebhook(secret, header string, body []byte) error {
	return verifyAt(secret, header, body, time.Now())
}

func verifyAt(secret, header string, body []byte, now time.Time) error {
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrNoSignature
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + string(body)))
	want := m.Sum(nil)
	matched := false
	for _, s := range sigs {
		got, err := hex.DecodeString(s)
		if err == nil && hmac.Equal(got, want) {
			matched = true
		}
	}
	if !matched {
		return ErrBadSignature
	}
	if d := now.Sub(time.Unix(t, 0)); d > WebhookTolerance || d < -WebhookTolerance {
		return ErrStaleSignature
	}
	return nil
}

// ParseWebhook verifies a delivery and decodes its event.
func ParseWebhook(secret, header string, body []byte) (Event, error) {
	var ev Event
	if err := VerifyWebhook(secret, header, body); err != nil {
		return ev, err
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return ev, err
	}
	return ev, nil
}

// WebhookHandler serves Courier's webhook deliveries: it verifies each
// one's signature (400 when it fails, so a forged or replayed request is
// never handled) and calls fn with the event. fn's error answers 500, and
// Courier retries the delivery with backoff for about a day; nil answers
// 204. The webhook must use the "courier" format.
func WebhookHandler(secret string, fn func(ctx context.Context, ev Event) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes+1))
		if err == nil && int64(len(body)) > maxWebhookBodyBytes {
			err = errMaxWebhookBody
		}
		if err != nil {
			http.Error(w, "unreadable body", http.StatusBadRequest)
			return
		}
		ev, err := ParseWebhook(secret, r.Header.Get(SignatureHeader), body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := fn(r.Context(), ev); err != nil {
			http.Error(w, "handler failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
