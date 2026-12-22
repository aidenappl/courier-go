//go:build contract

// Contract tests against a running courier-api: go test -tags contract ./...
// with COURIER_TEST_URL (e.g. http://localhost:8110), COURIER_TEST_KEY (a
// crr_ key for an app in shadow mode, so nothing is delivered) and
// COURIER_TEST_FROM (an address on a domain the app may send from), and
// optionally COURIER_TEST_CAPTURE_KEY (a crr_test_ key for the same app). See
// AGENTS.md "Contract tests". They add one suppression for a random
// @example.com address.

package courier

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

func contractClient(t *testing.T) (*Client, string) {
	t.Helper()
	u, key, from := os.Getenv("COURIER_TEST_URL"), os.Getenv("COURIER_TEST_KEY"), os.Getenv("COURIER_TEST_FROM")
	if u == "" || key == "" || from == "" {
		t.Skip("COURIER_TEST_URL, COURIER_TEST_KEY and COURIER_TEST_FROM are needed")
	}
	return New(key, WithBaseURL(u), WithMaxRetries(0)), from
}

func randomAddress() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "courier-go-" + hex.EncodeToString(b[:]) + "@example.com"
}

func TestContract(t *testing.T) {
	c, from := contractClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	app, err := c.App(ctx)
	if err != nil {
		t.Fatalf("App: %v", err)
	}
	t.Logf("app %s, mode %s", app.Slug, app.Mode)

	t.Run("bad key", func(t *testing.T) {
		_, err := New("crr_live_"+hex.EncodeToString(make([]byte, 16)), WithBaseURL(c.baseURL)).App(ctx)
		var e *Error
		if !errors.Is(err, ErrUnauthorized) || !errors.As(err, &e) || e.RequestID == "" {
			t.Errorf("err %v", err)
		}
	})

	t.Run("validate", func(t *testing.T) {
		v, err := c.Validate(ctx, "someone@gmial.com", "")
		if err != nil || v.Email == "" || v.Result == "" {
			t.Fatalf("%+v %v", v, err)
		}
	})

	t.Run("send and fetch", func(t *testing.T) {
		to := randomAddress()
		res, err := c.Send(ctx, Message{From: from, To: To(to), Subject: "courier-go {{n}}", Text: "contract test {{n}}",
			Data: map[string]any{"n": 1}, Tags: []string{"courier-go-contract"}, Sandbox: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Messages) != 1 || res.Messages[0].ID == "" {
			t.Fatalf("%+v", res)
		}
		m, err := c.Message(ctx, res.Messages[0].ID)
		if err != nil || m.To != to || m.Subject != "courier-go 1" || m.BatchID != res.BatchID {
			t.Fatalf("%+v %v", m, err)
		}
	})

	t.Run("tracking override", func(t *testing.T) {
		res, err := c.Send(ctx, Message{From: from, To: To(randomAddress()), Subject: "x", HTML: `<a href="https://example.com">x</a>`,
			Sandbox: true, Tracking: &Tracking{Opens: Bool(true), Clicks: Bool(false)}})
		if err != nil || len(res.Messages) != 1 {
			t.Fatalf("%+v %v", res, err)
		}
	})

	t.Run("test key captures", func(t *testing.T) {
		k := os.Getenv("COURIER_TEST_CAPTURE_KEY")
		if k == "" {
			t.Skip("COURIER_TEST_CAPTURE_KEY not set")
		}
		res, err := New(k, WithBaseURL(c.baseURL)).Send(ctx, Message{From: from, To: To(randomAddress()), Subject: "x", Text: "x"})
		if err != nil || res.Messages[0].Status != StatusCaptured {
			t.Fatalf("%+v %v", res, err)
		}
	})

	t.Run("idempotent replay", func(t *testing.T) {
		msg := Message{From: from, To: To(randomAddress()), Subject: "x", Text: "x", Sandbox: true, IdempotencyKey: "courier-go-" + randomAddress()}
		a, err := c.Send(ctx, msg)
		if err != nil {
			t.Fatal(err)
		}
		b, err := c.Send(ctx, msg)
		if err != nil || b.BatchID != a.BatchID {
			t.Errorf("replay %+v %v, first batch %s", b, err, a.BatchID)
		}
	})

	t.Run("send many", func(t *testing.T) {
		res, err := c.SendMany(ctx, Message{From: from, Subject: "default", Text: "hi {{who}}", Sandbox: true},
			Personalization{To: To(randomAddress()), Data: map[string]any{"who": "a"}},
			Personalization{To: To(randomAddress(), randomAddress()), Subject: "for b"})
		if err != nil || len(res.Messages) != 3 {
			t.Fatalf("%+v %v", res, err)
		}
	})

	t.Run("all suppressed", func(t *testing.T) {
		gone := randomAddress()
		suppress(t, c, gone)
		_, err := c.Send(ctx, Message{From: from, To: To(gone), Subject: "x", Text: "x"})
		var e *Error
		if !errors.Is(err, ErrSuppressed) || !errors.As(err, &e) {
			t.Fatalf("err %v", err)
		}
		if len(e.Suppressed) != 1 || e.Suppressed[0].Email != gone || e.BatchID == "" {
			t.Errorf("%+v", e)
		}
		// One fine recipient: a 202 with the suppressed one marked.
		res, err := c.Send(ctx, Message{From: from, To: To(gone, randomAddress()), Subject: "x", Text: "x", Sandbox: true})
		if err != nil || res.Messages[0].Status != StatusSuppressed {
			t.Errorf("partial %+v %v", res, err)
		}
	})
}

// suppress adds a manual suppression (not wrapped by the client yet).
func suppress(t *testing.T, c *Client, email string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"email": email, "detail": "courier-go contract test"})
	req, _ := http.NewRequest(http.MethodPost, c.baseURL+"/v1/suppressions", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+string(*c.key))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		t.Fatalf("suppress: HTTP %d", res.StatusCode)
	}
}
