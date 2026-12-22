package courier

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const secret = "whsec_0123456789abcdef"

// sign is courier-api's services.SignWebhook.
func sign(secret string, t int64, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strconv.FormatInt(t, 10) + "." + body))
	return fmt.Sprintf("t=%d,v1=%s", t, hex.EncodeToString(m.Sum(nil)))
}

const delivery = `{"id":"ev1","type":"bounced","created_at":"2026-12-01T00:00:00Z","data":{"id":"ev1","message_id":"m1","type":"bounced","recipient":"a@example.com","code":550,"enhanced_code":"5.1.1","detail":"no such user","mx":null,"classification":"InvalidRecipient","occurred_at":"2026-12-01T00:00:00Z"}}`

func TestVerifyWebhook(t *testing.T) {
	now := time.Now().Unix()
	cases := []struct {
		name   string
		header string
		body   string
		want   error
	}{
		{"valid", sign(secret, now, delivery), delivery, nil},
		{"valid, spaces and a second v1", sign(secret, now, delivery) + ", v1=00", delivery, nil},
		{"tampered body", sign(secret, now, delivery), delivery + " ", ErrBadSignature},
		{"wrong secret", sign("whsec_other", now, delivery), delivery, ErrBadSignature},
		{"older than 5 minutes", sign(secret, now-301, delivery), delivery, ErrStaleSignature},
		{"from the future", sign(secret, now+301, delivery), delivery, ErrStaleSignature},
		{"just inside", sign(secret, now-290, delivery), delivery, nil},
		{"empty", "", delivery, ErrNoSignature},
		{"no v1", fmt.Sprintf("t=%d", now), delivery, ErrNoSignature},
		{"bad t", "t=x,v1=00", delivery, ErrNoSignature},
		{"v1 not hex", fmt.Sprintf("t=%d,v1=zz", now), delivery, ErrBadSignature},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := VerifyWebhook(secret, tc.header, []byte(tc.body)); !errors.Is(err, tc.want) {
				t.Errorf("err %v, want %v", err, tc.want)
			}
		})
	}
}

func TestWebhookHandler(t *testing.T) {
	var got Event
	fail := false
	h := WebhookHandler(secret, func(_ context.Context, ev Event) error {
		got = ev
		if fail {
			return errors.New("db down")
		}
		return nil
	})
	post := func(header, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/hooks/courier", strings.NewReader(body))
		if header != "" {
			r.Header.Set(SignatureHeader, header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	now := time.Now().Unix()
	if c := post(sign(secret, now, delivery), delivery); c != 204 {
		t.Fatalf("valid: %d", c)
	}
	if got.Type != "bounced" || got.Data.Code == nil || *got.Data.Code != 550 || *got.Data.Classification != "InvalidRecipient" {
		t.Errorf("event %+v", got)
	}
	got = Event{}
	if c := post(sign(secret, now-600, delivery), delivery); c != 400 || got.ID != "" {
		t.Errorf("stale: %d, handler called: %v", c, got.ID != "")
	}
	if c := post("", delivery); c != 400 {
		t.Errorf("unsigned: %d", c)
	}
	fail = true
	if c := post(sign(secret, now, delivery), delivery); c != 500 {
		t.Errorf("handler error: %d", c)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
	big := strings.Repeat("x", int(maxWebhookBodyBytes)+1)
	if c := post(sign(secret, now, big), big); c != 400 {
		t.Errorf("oversized: %d", c)
	}
}
