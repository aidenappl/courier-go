package courier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder is a fake Courier: it answers from a script, one entry per
// request, and keeps what it saw.
type recorder struct {
	mu      sync.Mutex
	answers []answer
	seen    []*http.Request
	bodies  [][]byte
}

type answer struct {
	status  int
	body    string
	headers map[string]string
}

func (rc *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	rc.seen = append(rc.seen, r)
	rc.bodies = append(rc.bodies, b)
	a := answer{status: 500, body: `{"error":{"code":"script_exhausted","message":"no more answers"}}`}
	if len(rc.answers) > 0 {
		a, rc.answers = rc.answers[0], rc.answers[1:]
	}
	rc.mu.Unlock()
	for k, v := range a.headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = io.WriteString(w, a.body)
}

func newTest(t *testing.T, answers ...answer) (*Client, *recorder) {
	t.Helper()
	rc := &recorder{answers: answers}
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)
	c := New("crr_live_test", WithBaseURL(srv.URL+"/"))
	c.backoff = func(int) time.Duration { return time.Millisecond }
	return c, rc
}

const okSend = `{"batch_id":"b1","messages":[{"id":"m1","to":"sam@example.com","status":"queued"}]}`

func TestSendRequest(t *testing.T) {
	c, rc := newTest(t, answer{status: 202, body: okSend})
	res, err := c.Send(context.Background(), Message{
		From: "hello@app.test", To: To("Sam <sam@example.com>"), Subject: "Hi {{name}}",
		HTML: "<p>hi</p>", Data: map[string]any{"name": "Sam"}, Tags: []string{"welcome"},
		Tracking: &Tracking{Clicks: Bool(false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.BatchID != "b1" || len(res.Messages) != 1 || res.Messages[0].Status != StatusQueued {
		t.Fatalf("result %+v", res)
	}
	r := rc.seen[0]
	if r.Method != "POST" || r.URL.Path != "/v1/send" {
		t.Fatalf("%s %s", r.Method, r.URL.Path)
	}
	for h, want := range map[string]string{"Authorization": "Bearer crr_live_test", "Content-Type": "application/json", "User-Agent": "courier-go/" + Version} {
		if got := r.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	if r.Header.Get("Idempotency-Key") == "" {
		t.Error("no Idempotency-Key")
	}
	var body map[string]any
	if err := json.Unmarshal(rc.bodies[0], &body); err != nil {
		t.Fatal(err)
	}
	to := body["to"].([]any)[0].(map[string]any)
	if to["email"] != "sam@example.com" || to["name"] != "Sam" {
		t.Errorf("to = %v", to)
	}
	if tr, _ := json.Marshal(body["tracking"]); string(tr) != `{"clicks":false}` {
		t.Errorf("tracking = %s, want clicks off and opens left to the app", tr)
	}
	for _, absent := range []string{"personalizations", "sandbox", "IdempotencyKey", "send_at"} {
		if _, ok := body[absent]; ok {
			t.Errorf("body carries %q", absent)
		}
	}
}

func TestSendMany(t *testing.T) {
	c, rc := newTest(t, answer{status: 202, body: okSend})
	_, err := c.SendMany(context.Background(), Message{Template: "welcome", To: To("ignored@example.com")},
		Personalization{To: To("a@example.com"), Data: map[string]any{"n": 1}},
		Personalization{To: To("b@example.com"), Subject: "B"})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		To               []Recipient       `json:"to"`
		Personalizations []Personalization `json:"personalizations"`
	}
	_ = json.Unmarshal(rc.bodies[0], &body)
	if len(body.Personalizations) != 2 || body.Personalizations[1].Subject != "B" {
		t.Fatalf("personalizations %+v", body.Personalizations)
	}
	if _, err := c.SendMany(context.Background(), Message{}); err == nil {
		t.Error("SendMany with no personalizations succeeded")
	}
	if _, err := c.Send(context.Background(), Message{}); !errors.Is(err, ErrValidation) {
		t.Errorf("Send with no To: %v", err)
	}
}

func TestIdempotencyKey(t *testing.T) {
	t.Run("one per call, reused across retries", func(t *testing.T) {
		c, rc := newTest(t, answer{status: 503, body: `{}`}, answer{status: 500, body: `{}`}, answer{status: 202, body: okSend},
			answer{status: 202, body: okSend})
		ctx := context.Background()
		if _, err := c.Send(ctx, Message{To: To("a@example.com")}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Send(ctx, Message{To: To("a@example.com")}); err != nil {
			t.Fatal(err)
		}
		k := rc.seen[0].Header.Get("Idempotency-Key")
		for i := 1; i < 3; i++ {
			if got := rc.seen[i].Header.Get("Idempotency-Key"); got != k {
				t.Errorf("attempt %d key %q, want %q", i, got, k)
			}
			if string(rc.bodies[i]) != string(rc.bodies[0]) {
				t.Errorf("attempt %d body differs", i)
			}
		}
		if rc.seen[3].Header.Get("Idempotency-Key") == k {
			t.Error("a second call reused the first call's key")
		}
	})
	t.Run("caller's key", func(t *testing.T) {
		c, rc := newTest(t, answer{status: 202, body: okSend})
		if _, err := c.Send(context.Background(), Message{To: To("a@example.com"), IdempotencyKey: "order-9"}); err != nil {
			t.Fatal(err)
		}
		if got := rc.seen[0].Header.Get("Idempotency-Key"); got != "order-9" {
			t.Errorf("key %q", got)
		}
	})
}

func TestRetries(t *testing.T) {
	limited := answer{status: 429, body: `{"error":{"code":"rate_limited","message":"slow down"}}`, headers: map[string]string{"Retry-After": "0"}}
	cases := []struct {
		name     string
		retries  int
		answers  []answer
		requests int
		wantErr  error
	}{
		{"429 then ok", 2, []answer{limited, {status: 202, body: okSend}}, 2, nil},
		{"5xx exhausts retries", 2, []answer{{status: 502}, {status: 503}, {status: 500}}, 3, nil},
		{"429 exhausts retries", 1, []answer{limited, limited}, 2, ErrRateLimited},
		{"daily limit is final", 2, []answer{{status: 429, body: `{"error":{"code":"daily_limit","message":"x"}}`}}, 1, ErrRateLimited},
		{"no retries", 0, []answer{{status: 503}}, 1, nil},
		{"4xx is final", 2, []answer{{status: 400, body: `{"error":{"code":"invalid_json","message":"x"}}`}}, 1, ErrValidation},
		{"401 is final", 2, []answer{{status: 401, body: `{"error":{"code":"invalid_key","message":"x"}}`}}, 1, ErrUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, rc := newTest(t, tc.answers...)
			WithMaxRetries(tc.retries)(c)
			_, err := c.Send(context.Background(), Message{To: To("a@example.com")})
			if len(rc.seen) != tc.requests {
				t.Errorf("%d requests, want %d", len(rc.seen), tc.requests)
			}
			wantOK := tc.answers[len(tc.answers)-1].status == 202
			if wantOK != (err == nil) {
				t.Fatalf("err = %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestRetryAfterHonoured(t *testing.T) {
	c, rc := newTest(t, answer{status: 429, body: `{}`, headers: map[string]string{"Retry-After": "1"}}, answer{status: 202, body: okSend})
	c.backoff = func(int) time.Duration { t.Error("backoff used despite Retry-After"); return 0 }
	start := time.Now()
	if _, err := c.Send(context.Background(), Message{To: To("a@example.com")}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Errorf("retried after %v, want about 1s", d)
	}
	if len(rc.seen) != 2 {
		t.Errorf("%d requests", len(rc.seen))
	}
}

func TestRetryAfterParse(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "3": 3 * time.Second, "-4": 0, "junk": 0, "9999": maxRetryAfter} {
		if got := retryAfter(in); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", in, got, want)
		}
	}
	if got := retryAfter(time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)); got < 8*time.Second || got > 10*time.Second {
		t.Errorf("HTTP date: %v", got)
	}
}

func TestContextStopsRetries(t *testing.T) {
	c, rc := newTest(t, answer{status: 503}, answer{status: 503}, answer{status: 503})
	c.backoff = func(int) time.Duration { return time.Hour }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Send(ctx, Message{To: To("a@example.com")})
	if !errors.Is(err, context.DeadlineExceeded) || len(rc.seen) != 1 {
		t.Fatalf("err %v after %d requests", err, len(rc.seen))
	}
}

func TestErrors(t *testing.T) {
	supp := `{"error":{"code":"suppressed","message":"a@example.com is suppressed (bounce): nothing was sent","doc":"https://courier.appleby.cloud/docs/suppressions",` +
		`"suppressed":[{"email":"a@example.com","reason":"bounce"}],"batch_id":"b9"}}`
	cases := []struct {
		name   string
		a      answer
		is     error
		isNot  []error
		code   string
		status int
	}{
		{"suppressed", answer{status: 422, body: supp, headers: map[string]string{"X-Request-Id": "req-1"}}, ErrSuppressed, []error{ErrValidation}, "suppressed", 422},
		{"other 422", answer{status: 422, body: `{"error":{"code":"domain_not_verified","message":"x"}}`}, ErrValidation, []error{ErrSuppressed}, "domain_not_verified", 422},
		{"413", answer{status: 413, body: `{"error":{"code":"too_large","message":"x"}}`}, ErrValidation, nil, "too_large", 413},
		{"401", answer{status: 401, body: `{"error":{"code":"invalid_key","message":"x"}}`}, ErrUnauthorized, []error{ErrValidation}, "invalid_key", 401},
		{"not the envelope", answer{status: 403, body: `<html>forbidden</html>`}, nil, []error{ErrValidation, ErrUnauthorized}, "http_403", 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTest(t, tc.a)
			_, err := c.Send(context.Background(), Message{To: To("a@example.com")})
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("err %T %v", err, err)
			}
			if e.Code != tc.code || e.Status != tc.status {
				t.Errorf("got %d %s", e.Status, e.Code)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("not %v", tc.is)
			}
			for _, n := range tc.isNot {
				if errors.Is(err, n) {
					t.Errorf("matches %v", n)
				}
			}
		})
	}
	c, _ := newTest(t, answer{status: 422, body: supp, headers: map[string]string{"X-Request-Id": "req-1"}})
	_, err := c.Send(context.Background(), Message{To: To("a@example.com")})
	var e *Error
	errors.As(err, &e)
	if e.RequestID != "req-1" || e.BatchID != "b9" || len(e.Suppressed) != 1 || e.Suppressed[0].Reason != "bounce" || e.Doc == "" {
		t.Errorf("suppressed detail %+v", e)
	}
}

func TestKeyFromEnv(t *testing.T) {
	t.Setenv("COURIER_KEY", "crr_live_env")
	if *New("").key != "crr_live_env" || *New("crr_live_x").key != "crr_live_x" {
		t.Error("COURIER_KEY not used for an empty key only")
	}
	t.Setenv("COURIER_KEY", "")
	_, err := New("", WithBaseURL("http://127.0.0.1:1")).App(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("no key: %v", err)
	}
}

func TestKeyNeverLeaks(t *testing.T) {
	key := "crr_live_" + strings.Repeat("ab", 16)
	c, _ := newTest(t, answer{status: 401, body: `{"error":{"code":"invalid_key","message":"invalid key"}}`})
	k := apiKey(key)
	c.key = &k
	_, err := c.App(context.Background())
	_, netErr := New(key, WithBaseURL("http://127.0.0.1:1"), WithMaxRetries(0)).App(context.Background())
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%v", *c), fmt.Sprintf("%+v %x %q", *c, *c.key, *c.key), err.Error(), netErr.Error()} {
		if strings.Contains(s, key) || strings.Contains(s, strings.Repeat("ab", 16)) {
			t.Errorf("key leaked in %q", s)
		}
	}
}

func TestOptions(t *testing.T) {
	h := &http.Client{}
	c := New("k", WithTimeout(time.Second), WithMaxRetries(5), WithHTTPClient(h), WithBaseURL("http://x/"))
	if c.timeout != time.Second || c.maxRetries != 5 || c.http != h || c.baseURL != "http://x" {
		t.Errorf("%+v", c)
	}
	d := New("k")
	if d.baseURL != DefaultBaseURL || d.timeout != DefaultTimeout || d.maxRetries != DefaultMaxRetries {
		t.Errorf("defaults %+v", d)
	}
}

func TestResubscribe(t *testing.T) {
	c, rc := newTest(t,
		answer{status: 200, body: `{"email":"a@example.org","group":"newsletter","removed":1,"suppressed":null}`},
		answer{status: 200, body: `{"email":"b@example.org","group":"","removed":0,"suppressed":"bounce"}`},
	)
	ctx := context.Background()
	r, err := c.Resubscribe(ctx, "a@example.org", "newsletter")
	if err != nil || r.Removed != 1 || r.Suppressed != nil {
		t.Fatalf("%+v %v", r, err)
	}
	if rc.seen[0].Method != "POST" || rc.seen[0].URL.Path != "/v1/suppressions/resubscribe" || string(rc.bodies[0]) != `{"email":"a@example.org","group":"newsletter"}` {
		t.Errorf("request %s %s %s", rc.seen[0].Method, rc.seen[0].URL.Path, rc.bodies[0])
	}
	r, err = c.Resubscribe(ctx, "b@example.org", "")
	if err != nil || r.Removed != 0 || r.Suppressed == nil || *r.Suppressed != "bounce" {
		t.Fatalf("%+v %v", r, err)
	}
	if string(rc.bodies[1]) != `{"email":"b@example.org"}` {
		t.Errorf("app-wide body %s", rc.bodies[1])
	}
}

func TestValidateAppMessage(t *testing.T) {
	c, rc := newTest(t,
		answer{status: 200, body: `{"email":"a@gmial.com","result":"risky","suggestion":"a@gmail.com","suppressed":false,"disposable":false,"mx":true}`},
		answer{status: 200, body: `{"id":1,"org_id":2,"slug":"ledger","name":"Ledger","mode":"live","paused_reason":null,"default_from":null,"tracking_opens":true,"tracking_clicks":false,"daily_limit":1000,"minute_limit":60,"created_at":"2026-12-01T00:00:00Z"}`},
		answer{status: 200, body: `{"id":"m/1","app_id":1,"batch_id":"b","from":"f","to":"t","subject":"s","template_id":null,"template_version":null,"group_id":null,"tags":[],"metadata":{},"status":"delivered","status_detail":null,"source":"api","send_at":"2026-12-01T00:00:00Z","injected_at":null,"delivered_at":null,"created_at":"2026-12-01T00:00:00Z","events":[{"id":"e","message_id":"m/1","type":"delivered","recipient":null,"code":250,"enhanced_code":null,"detail":null,"mx":null,"classification":null,"occurred_at":"2026-12-01T00:00:00Z"}]}`},
	)
	ctx := context.Background()
	v, err := c.Validate(ctx, "a@gmial.com", "news")
	if err != nil || v.Suggestion != "a@gmail.com" || !v.MX {
		t.Fatalf("%+v %v", v, err)
	}
	if string(rc.bodies[0]) != `{"email":"a@gmial.com","group":"news"}` || rc.seen[0].Header.Get("Idempotency-Key") != "" {
		t.Errorf("validate request %s", rc.bodies[0])
	}
	a, err := c.App(ctx)
	if err != nil || a.Slug != "ledger" || rc.seen[1].Method != "GET" {
		t.Fatalf("%+v %v", a, err)
	}
	m, err := c.Message(ctx, "m/1")
	if err != nil || len(m.Events) != 1 || *m.Events[0].Code != 250 {
		t.Fatalf("%+v %v", m, err)
	}
	if rc.seen[2].URL.EscapedPath() != "/v1/messages/m%2F1" {
		t.Errorf("path %s", rc.seen[2].URL.EscapedPath())
	}
}
