# courier-go

Go client for Courier, appleby.cloud's transactional email API.

> **appleby.cloud** · Go SDK · REST `/v1` · standard library only

---

## Overview

Send email, validate addresses and receive delivery webhooks from a Go backend with an
app's `crr_live_` server key (or a `crr_test_` key, whose sends are captured and never
delivered). The types mirror Courier's OpenAPI description,
[`/v1/openapi.json`](https://courier.appleby.cloud/v1/openapi.json).

```sh
go get github.com/aidenappl/courier-go
```

Go 1.22 or newer. No dependencies outside the standard library.

> The module path is `github.com/aidenappl/courier-go`. A vanity path
> (`appleby.cloud/courier-go`) would need a `go-import` meta page on appleby.cloud: not set
> up yet, so import the GitHub path.

## Sending

```go
client := courier.New(os.Getenv("COURIER_KEY")) // an empty key reads COURIER_KEY too

res, err := client.Send(ctx, courier.Message{
	From:    "Ledger <hello@ledger.appleby.cloud>",
	To:      courier.To("Sam <sam@example.com>"),
	Subject: "Welcome, {{name}}",
	HTML:    "<p>Hi {{name}}, thanks for joining.</p>",
	Data:    map[string]any{"name": "Sam"},
	Tags:    []string{"welcome"},
})
if err != nil {
	return err
}
for _, m := range res.Messages {
	log.Printf("%s: %s", m.To, m.Status) // queued, suppressed, shadowed, captured or rejected
}
```

A template instead of inline content (version 0 is the published one):

```go
client.Send(ctx, courier.Message{
	To:       courier.To("sam@example.com"),
	Template: "password-reset",
	Data:     map[string]any{"link": link},
	Group:    "account", // unsubscribe group
})
```

`Template` names a template of the key's app **or of its organization**. Courier looks for
the app's own template first (by slug, id or alias such as a SendGrid `d-…` id), then the
organization's. `"org:<slug>"` names the organization's explicitly, past an app template of
the same slug:

```go
client.Send(ctx, courier.Message{To: courier.To("sam@example.com"), Template: "org:welcome"})
```

App first means that adding an organization template never changes what an app with its own
template of that name sends. The message records the template id and version actually sent
(`client.Message(ctx, id)`), and an organization template's unsubscribe group is looked up in the sending app.

Per-recipient data with `SendMany` (personalizations; 1–1000 recipients in all):

```go
client.SendMany(ctx, courier.Message{Template: "weekly-digest"},
	courier.Personalization{To: courier.To("a@example.com"), Data: map[string]any{"count": 3}},
	courier.Personalization{To: courier.To("b@example.com"), Data: map[string]any{"count": 9}, Subject: "9 new items"},
)
```

Other `Message` fields: `ReplyTo`, `Headers`, `Metadata`, `Attachments` (base64,
inline images with `ContentID`), `SendAt` (up to 72 h ahead), `Sandbox` (validate and
record, never send), and `Tracking` to override the app's open and click tracking for one
send:

```go
courier.Message{..., Tracking: &courier.Tracking{Clicks: courier.Bool(false)}} // opens: the app's setting
```

`Validate` checks an address without sending (syntax, typos, disposable domains, MX,
suppressions): `client.Validate(ctx, "sam@gmial.com", "")` → `Result: "risky",
Suggestion: "sam@gmail.com"`. `App` returns the key's app (a cheap key check) and
`Message` fetches one message with its events.

`Resubscribe` undoes an unsubscribe when the person opts in again (a confirmed
newsletter sign-up, a notification setting turned back on):
`client.Resubscribe(ctx, "sam@example.org", "newsletter")`. An empty group lifts the
app-wide unsubscribe. It never lifts bounces, complaints or manual blocks; `Suppressed`
says if the address is still blocked for that group and why.

## Idempotency and retries

- Every send carries an `Idempotency-Key`: `Message.IdempotencyKey`, or one generated per
  call. Retries of that call reuse it, so a retried send is never sent twice.
- Courier replays a stored answer for the same key for 24 hours, but stores only
  answers of a send that ran (202, and the all-suppressed 422 `suppressed`) or of an
  invalid request (400, 413). A refusal that sent nothing is not stored: 403
  `domain_not_granted`, 404 `unknown_template`/`unknown_template_version`, 422
  `domain_not_verified`/`template_not_published`/`template_error`, 423 `app_paused`,
  429 `rate_limited`/`daily_limit` and 5xx. Retry those with the **same** key once the
  cause is fixed; you don't need a new one.
- A 429 or 5xx answer, a network error or an attempt timeout is retried
  `WithMaxRetries` times (default 2), backing off 500 ms, 1 s, 2 s, … (capped at 8 s,
  with jitter), or as long as `Retry-After` says (capped at a minute).
- The `daily_limit` 429 is not retried: it won't lift in seconds.
- `WithTimeout` bounds each attempt (default 30 s). The `ctx` bounds the whole call.

```go
client := courier.New(key,
	courier.WithTimeout(10*time.Second),
	courier.WithMaxRetries(4),
	courier.WithBaseURL("http://localhost:8110"), // default https://courier.appleby.cloud
	courier.WithHTTPClient(myClient),
)
```

## Errors

Every refusal is a `*courier.Error` with `Status`, `Code` (stable, machine-readable),
`Message`, `Doc` and `RequestID` (quote it when reporting a problem). Match broad cases
with the sentinels:

| Sentinel | When |
|---|---|
| `ErrSuppressed` | 422 `suppressed`: **every** recipient is suppressed and nothing was sent. `Error.Suppressed` lists each address and its reason; `Error.BatchID` finds the recorded messages. If only some are suppressed, the send succeeds and those come back with status `suppressed`. |
| `ErrUnauthorized` | 401: a missing, invalid or revoked key. |
| `ErrRateLimited` | 429: `rate_limited` (per minute, after the retries) or `daily_limit`. |
| `ErrValidation` | 400, 413, or another 422: a bad field, an unverified domain, an unpublished template, … `Code` says which. |

```go
_, err := client.Send(ctx, msg)
var cerr *courier.Error
switch {
case errors.Is(err, courier.ErrSuppressed):
	errors.As(err, &cerr)
	for _, s := range cerr.Suppressed {
		log.Printf("%s is suppressed (%s)", s.Email, s.Reason)
	}
case errors.As(err, &cerr) && cerr.Code == "domain_not_verified":
	// ...
}
```

The full code list is in the OpenAPI description, per operation.

## Webhooks

Courier signs each delivery with `Courier-Signature: t=<unix>,v1=<hex HMAC-SHA256 of
"<t>.<body>">`, keyed by the webhook's `whsec_` secret (shown once, when it is created).
`WebhookHandler` verifies it, refuses timestamps more than 5 minutes off, and calls you
with the event:

```go
http.Handle("/hooks/courier", courier.WebhookHandler(os.Getenv("COURIER_WEBHOOK_SECRET"),
	func(ctx context.Context, ev courier.Event) error {
		if ev.Type == "bounced" {
			return markBounced(ctx, *ev.Data.Recipient)
		}
		return nil
	}))
```

A bad or stale signature answers 400 and never reaches your function. Your error answers
500, and Courier retries the delivery with backoff for about a day. Return nil (204) for
events you don't handle. Events: `delivered`, `deferred`, `bounced`, `expired`, `failed`,
`complained`, `opened`, `clicked`.

With a framework of its own, verify the raw body yourself:

```go
if err := courier.VerifyWebhook(secret, r.Header.Get(courier.SignatureHeader), body); err != nil {
	return 400
}
ev, err := courier.ParseWebhook(secret, header, body) // verifies and decodes
```

The webhook must use the `courier` format (the default), not `sendgrid`.

## Not wrapped yet

Templates, suppression listing and editing (beyond `Resubscribe`), groups, webhook management and message listing are in the API
(see the OpenAPI description) but not in this client yet. Call them with any HTTP client
and the same key.

The template endpoints (`/v1/templates…`) return each template's `scope` (`app` or `org`),
`overridden` (an org template hidden by the app's own of the same slug), `test_data`, and
`app_id: null` for an organization template. Nothing in this client reads them, so current
versions work unchanged.

## Development

```sh
dev check   # gofmt -s -w . && go vet ./... && go test ./...
```

`AGENTS.md` has the conventions, the spec drift check and how to run the contract tests
against a local courier-api.

## License

MIT
