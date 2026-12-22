// Package courier is the Go client for Courier, appleby.cloud's
// transactional email API (https://courier.appleby.cloud).
//
//	client := courier.New(os.Getenv("COURIER_KEY"))
//	res, err := client.Send(ctx, courier.Message{
//		From:    "Ledger <hello@ledger.appleby.cloud>",
//		To:      courier.To("sam@example.com"),
//		Subject: "Welcome, {{name}}",
//		HTML:    "<p>Hi {{name}}</p>",
//		Data:    map[string]any{"name": "Sam"},
//	})
//	if errors.Is(err, courier.ErrSuppressed) { ... }
//
// Types mirror the API's OpenAPI description (/v1/openapi.json, checked in
// as testdata/openapi.json and compared field by field in the tests).
package courier

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Version is the library version, sent in the User-Agent.
const Version = "0.1.0"

// DefaultBaseURL is Courier's public origin.
const DefaultBaseURL = "https://courier.appleby.cloud"

// Defaults for the options.
const (
	DefaultTimeout    = 30 * time.Second
	DefaultMaxRetries = 2
)

// Client calls Courier's /v1 API with one app's server key. It is safe for
// concurrent use.
type Client struct {
	// key is behind a pointer so printing a Client by value shows an
	// address, never the key (fmt can't call String on unexported fields).
	key        *apiKey
	baseURL    string
	http       *http.Client
	timeout    time.Duration
	maxRetries int
	// backoff is the delay before retry n (0-based) when the answer names
	// none; tests shorten it.
	backoff func(n int) time.Duration
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL points the client at another Courier, e.g. a dev API
// ("http://localhost:8110").
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") } }

// WithTimeout bounds each attempt (default 30 s). The ctx passed to a call
// bounds the call, retries included.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// WithMaxRetries sets how many times a call is retried after a 429, a 5xx
// or a network error (default 2, so 3 attempts). 0 disables retries.
func WithMaxRetries(n int) Option {
	return func(c *Client) {
		if n >= 0 {
			c.maxRetries = n
		}
	}
}

// WithHTTPClient sets the http.Client to send with. Its Timeout, if any,
// applies too.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.http = h
		}
	}
}

// New makes a client for key, a crr_live_ or crr_test_ server key. An empty
// key reads COURIER_KEY.
func New(key string, opts ...Option) *Client {
	if key == "" {
		key = os.Getenv("COURIER_KEY")
	}
	k := apiKey(key)
	c := &Client{key: &k, baseURL: DefaultBaseURL, http: http.DefaultClient, timeout: DefaultTimeout,
		maxRetries: DefaultMaxRetries, backoff: defaultBackoff}
	for _, o := range opts {
		o(c)
	}
	return c
}

// String keeps the key out of logs: fmt prints a Client as this.
func (c *Client) String() string {
	return "courier.Client{" + c.baseURL + ", key " + c.key.String() + "}"
}

// GoString is String, for %#v.
func (c *Client) GoString() string { return c.String() }

// apiKey is the key, which formats as its prefix only, whatever the verb,
// even inside a Client printed by value.
type apiKey string

func (k apiKey) String() string {
	for _, p := range []string{"crr_live_", "crr_test_"} {
		if strings.HasPrefix(string(k), p) {
			return p + "[redacted]"
		}
	}
	if k == "" {
		return "(none)"
	}
	return "[redacted]"
}

// GoString is String, for %#v.
func (k apiKey) GoString() string { return k.String() }

// Format is String for every verb (%x and %q included).
func (k apiKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, k.String()) }

// defaultBackoff is 500 ms, 1 s, 2 s, ... capped at 8 s, with up to 25%
// jitter.
func defaultBackoff(n int) time.Duration {
	d := time.Duration(math.Min(float64(500*time.Millisecond)*math.Pow(2, float64(n)), float64(8*time.Second)))
	return d + time.Duration(mrand.Int64N(int64(d)/4+1))
}

// maxRetryAfter caps how long a Retry-After is honoured.
const maxRetryAfter = time.Minute

// do sends one call: body (nil for none) as JSON, retried on 429, 5xx and
// network errors with the same bytes and headers, so an Idempotency-Key is
// the same on every attempt. out receives a 2xx JSON answer.
func (c *Client) do(ctx context.Context, method, path string, body any, idemKey string, out any) error {
	if *c.key == "" {
		return &Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "no key: pass one to courier.New or set COURIER_KEY"}
	}
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return fmt.Errorf("courier: encoding the request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		err, retryAfter, retry := c.attempt(ctx, method, path, raw, idemKey, out)
		if !retry || attempt >= c.maxRetries {
			return err
		}
		wait := retryAfter
		if wait <= 0 {
			wait = c.backoff(attempt)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return errors.Join(err, ctx.Err())
		case <-t.C:
		}
	}
}

// attempt makes one request. It reports whether the error is worth a retry
// and how long the server asked to wait.
func (c *Client) attempt(ctx context.Context, method, path string, raw []byte, idemKey string, out any) (error, time.Duration, bool) {
	actx, cancel := ctx, context.CancelFunc(func() {})
	if c.timeout > 0 {
		actx, cancel = context.WithTimeout(ctx, c.timeout)
	}
	defer cancel()
	var rd io.Reader
	if raw != nil {
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(actx, method, c.baseURL+path, rd)
	if err != nil {
		return fmt.Errorf("courier: %w", err), 0, false
	}
	req.Header.Set("Authorization", "Bearer "+string(*c.key))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "courier-go/"+Version)
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	res, err := c.http.Do(req)
	if err != nil {
		// The caller's ctx ending is final; a timed-out attempt or a
		// network failure is retried.
		return fmt.Errorf("courier: %s %s: %w", method, path, err), 0, ctx.Err() == nil
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("courier: reading the answer: %w", err), 0, ctx.Err() == nil
	}
	if res.StatusCode/100 == 2 {
		if out != nil && len(b) > 0 {
			if err := json.Unmarshal(b, out); err != nil {
				return fmt.Errorf("courier: decoding the answer: %w", err), 0, false
			}
		}
		return nil, 0, false
	}
	e := errorFrom(res, b)
	// A daily limit won't lift within the retries; a per-minute one will.
	retry := (res.StatusCode == http.StatusTooManyRequests && e.Code != "daily_limit") || res.StatusCode >= 500
	return e, retryAfter(res.Header.Get("Retry-After")), retry
}

// retryAfter parses Retry-After (seconds or an HTTP date), capped.
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	var d time.Duration
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		d = time.Duration(s) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = time.Until(t)
	}
	return min(max(d, 0), maxRetryAfter)
}

// newIdempotencyKey is a random key for one call.
func newIdempotencyKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "courier-go-" + hex.EncodeToString(b[:])
}

// Send sends msg to msg.To, one message per recipient. The answer lists each
// recipient's outcome; a recipient that is suppressed comes back with
// status "suppressed". When every recipient is suppressed the error is an
// *Error matching ErrSuppressed, listing them.
//
// The call carries an Idempotency-Key (msg.IdempotencyKey, or a generated
// one), the same on every retry, so a retried send is never sent twice.
func (c *Client) Send(ctx context.Context, msg Message) (*SendResult, error) {
	if len(msg.To) == 0 {
		return nil, &Error{Status: http.StatusBadRequest, Code: "no_recipients", Message: "courier: Send needs To; use SendMany for personalizations"}
	}
	msg.Personalizations = nil
	return c.send(ctx, msg)
}

// SendMany sends msg once per personalization: each names its recipients
// and the data, subject, headers and metadata they get instead of msg's.
// msg.To, if set, are sent the shared content too. 1 to 1000 recipients
// in all.
func (c *Client) SendMany(ctx context.Context, msg Message, ps ...Personalization) (*SendResult, error) {
	if len(ps) == 0 {
		return nil, &Error{Status: http.StatusBadRequest, Code: "no_recipients", Message: "courier: SendMany needs at least one personalization"}
	}
	msg.Personalizations = ps
	return c.send(ctx, msg)
}

func (c *Client) send(ctx context.Context, msg Message) (*SendResult, error) {
	key := msg.IdempotencyKey
	if key == "" {
		key = newIdempotencyKey()
	}
	var res SendResult
	if err := c.do(ctx, http.MethodPost, "/v1/send", msg, key, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Validate checks an address without sending: syntax, a likely typo,
// disposable domains, MX and the app's suppressions (and group's, if
// group is set).
func (c *Client) Validate(ctx context.Context, email, group string) (*Validation, error) {
	var v Validation
	body := struct {
		Email string `json:"email"`
		Group string `json:"group,omitempty"`
	}{email, group}
	if err := c.do(ctx, http.MethodPost, "/v1/validate", body, "", &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// Resubscribe lifts the app's unsubscribe for email when the person has
// opted in again (POST /v1/suppressions/resubscribe): in group, or the
// app-wide unsubscribe when group is "". Bounces, complaints and manual
// blocks are never lifted; Suppressed says if the address is still blocked
// for the group and why. Calling it when nothing is suppressed is fine.
func (c *Client) Resubscribe(ctx context.Context, email, group string) (*Resubscribed, error) {
	var r Resubscribed
	body := struct {
		Email string `json:"email"`
		Group string `json:"group,omitempty"`
	}{email, group}
	if err := c.do(ctx, http.MethodPost, "/v1/suppressions/resubscribe", body, "", &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// App is the app the client's key acts on (GET /v1/app): a cheap way to
// check a key.
func (c *Client) App(ctx context.Context) (*App, error) {
	var a App
	if err := c.do(ctx, http.MethodGet, "/v1/app", nil, "", &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// pathEscape escapes one path segment.
func pathEscape(s string) string { return url.PathEscape(s) }

// Message fetches one message with its delivery events and body.
func (c *Client) Message(ctx context.Context, id string) (*MessageRecord, error) {
	var m MessageRecord
	if err := c.do(ctx, http.MethodGet, "/v1/messages/"+pathEscape(id), nil, "", &m); err != nil {
		return nil, err
	}
	return &m, nil
}
