# courier-go

## 1. What this repo is

The official Go client for Courier, appleby.cloud's transactional email API
(`courier.appleby.cloud`, server: `aidenappl/courier-api`). App backends use it to send
mail, validate addresses and receive signed delivery webhooks. It owns the client side
of Courier's REST `/v1` contract: auth, idempotency, retries, typed errors and webhook
verification. It does not own the contract: that is courier-api's hand-written OpenAPI
description (`openapi/openapi.json`, served at `/v1/openapi.json`). Plan: Nexus
**APL-892**; client libraries are **APL-919**.

## 2. Stack & dependencies

- Go 1.22 minimum (`go.mod`), library only, no `main`.
- **Standard library only.** Every backend imports this; keep it dependency-free (no
  `go.sum`).

## 3. Project structure

```text
courier.go          Client, options, New, the retrying request loop, Send/SendMany/
                    Validate/App/Message/Resubscribe, key redaction (apiKey)
types.go            Request and response types, mirroring the spec's schemas
errors.go           *Error, the sentinels (ErrSuppressed, ErrUnauthorized,
                    ErrRateLimited, ErrValidation), error envelope parsing
webhook.go          Event, VerifyWebhook, ParseWebhook, WebhookHandler
courier_test.go     Client tests against an httptest recorder (scripted answers)
webhook_test.go     Signature and handler tests (sign() is courier-api's SignWebhook)
spec_test.go        Drift check: every type's JSON fields vs testdata/openapi.json
contract_test.go    Build tag `contract`: against a running courier-api
testdata/openapi.json  The spec, copied from https://courier.appleby.cloud/v1/openapi.json
```

## 4. Running, building & testing

```sh
dev check            # gofmt -w -s . && go vet ./... && go test ./...
go test -race ./...  # what review expects
dev spec             # refresh testdata/openapi.json from production
```

CI (`.github/workflows/ci.yml`, on every PR into `main` and every push to `main`) runs
`gofmt -s -l`, `go mod tidy -diff`, `go vet ./...` (also with `-tags contract`) and
`go test -race ./...` on Go 1.22 and stable, on `ubuntu-latest`. It stays GitHub-hosted:
the repo is public, and fork pull requests must never reach the estate's self-hosted
runners.

### Contract tests

`contract_test.go` runs the client against a real courier-api. **courier-api's CI runs
them** (its `.github/workflows/contract.yml`, on every courier-api PR and push to `main`):
it checks out this repo at `main`, starts the API under test, bootstraps an app with
`scripts/contract/bootstrap.sh` and runs the command below. This repo's own CI doesn't (it
is public, courier-api is private), so a client change that needs a new API lands in
courier-api first. To run them by hand before a release:

1. In courier-api: `dev up`, then run the API (`dev run`, port 8110, or another port and
   database of your own).
2. In courier-api, `COURIER_URL=http://localhost:8110 COURIER_ADMIN_TOKEN=<dev admin token>
   scripts/contract/bootstrap.sh` prints the `COURIER_TEST_*` values (an org, an app in
   **shadow mode** so nothing is delivered, a granted domain, a `crr_live_` and a
   `crr_test_` key).
3. Run:

   ```sh
   COURIER_TEST_URL=http://localhost:8110 COURIER_TEST_KEY=crr_live_... \
   COURIER_TEST_CAPTURE_KEY=crr_test_... COURIER_TEST_FROM=hello@<domain> \
   go test -tags contract -run TestContract -v ./...
   ```

They cover a bad key, validate, send and fetch, the tracking override, a test key
capturing, idempotent replay, SendMany, and the all-suppressed 422 (each run adds one
suppression for a random `@example.com` address). Never point them at production.

## 5. How code is written here

- **Types follow the spec.** Every request/response type names the schema it mirrors.
  `TestTypesMatchSpec` fails when a field is missing on either side. When courier-api's
  spec changes: `dev spec`, then fix the types until the test passes. A field the client
  deliberately leaves out goes in that schema's `skip` list with a reason.
- **Requests:** JSON, `Authorization: Bearer <key>`, `User-Agent: courier-go/<Version>`.
  Optional fields are `omitempty`. Fields the API requires never are
  (`TestRequiredRequestFieldsAlwaysSent`). Tri-state booleans (`Tracking`) are `*bool`.
- **Idempotency.** `send` picks the key once (the caller's `Message.IdempotencyKey`, or
  a random `courier-go-<hex>`), and `do` re-sends the same bytes and headers on every
  attempt. Only sends carry a key.
- **Retries.** `do` retries 429 (except `daily_limit`), 5xx, network errors and attempt
  timeouts up to `maxRetries` times. A `Retry-After` (seconds or a date, capped at a
  minute) replaces the backoff. The caller's ctx ending stops everything.
- **Errors.** Every non-2xx answer is an `*Error`, built from the
  `{"error":{code,message,doc,suppressed?,batch_id?}}` envelope plus `X-Request-Id`. A
  non-envelope body (a proxy page) gets code `http_<status>`. The sentinels match by
  status and code in `(*Error).Is`. Never match on message text.
- **Key hygiene.** The key lives in `*apiKey`, which formats as its prefix plus
  `[redacted]` in every verb. It is behind a pointer so printing a `Client` by value shows
  an address. It only ever goes into the `Authorization` header. `TestKeyNeverLeaks` must
  keep passing. Build realistic key fixtures at runtime (GitGuardian scans PRs).
- **Webhooks.** The scheme is courier-api `services.SignWebhook`: HMAC-SHA256 keyed by
  the whole `whsec_…` string, over `"<t>.<body>"`, hex, `t=…,v1=…`. A tolerance of
  ±5 minutes, any matching `v1`, constant-time compare. The handler answers 400 on bad
  signatures, 500 on the callback's error (Courier retries), and 204 otherwise.

## 6. Domain & architecture

- **Keys.** `crr_live_` sends. `crr_test_` keys (C2) record every message as `captured`
  and never send. The client treats both the same.
- **Suppression.** A send where every recipient is suppressed is a 422 `suppressed`
  (`ErrSuppressed`, with the addresses and the batch id). Partial suppression is a 202
  with per-recipient `suppressed`.
- **Not wrapped yet:** templates, suppression listing and editing (only `Resubscribe` is), groups, webhooks CRUD, message listing.
  Add them as the API's callers need them, spec-checked like the rest.
- **Templates.** `Message.Template` is passed through as is: the API resolves it (the app's
  own template, then its organization's; `org:<slug>` for the organization's explicitly;
  courier-api AGENTS.md *Org templates*). Organization templates need no client change.

## 7. Ecosystem & related repos

- `aidenappl/courier-api`: the server and the OpenAPI description (C1, courier-api#12).
- `aidenappl/courier-web`: the dashboard; its docs page renders the same spec.
- `aidenappl/go-sns`, `aidenappl/go-geo`: the sibling clients whose layout and CI this
  repo follows.

## 8. Operations

A library: nothing deploys when it merges, and callers pick up a change by bumping
their pin. Tags (`v0.1.0` first; the `Version` constant names it) are Aiden's or the
orchestrator's call. A vanity import path (`appleby.cloud/courier-go`) would need DNS
and a `go-import` meta page; that's Aiden's call too.

## 9. Rules & guardrails

- Never log, print or put in an error the key or a webhook secret.
- Never retry a non-idempotent call without its Idempotency-Key.
- Never remove an exported name or field without noting it in the README.
- No deploy, publish or tag workflows. CI checks only. Pin actions by SHA.

### Nexus

Work for this repo lives in Nexus namespace `appleby`, tag `repo:courier-go`. Check it
before starting, and record pain points and follow-ups there.

## 10. Verification

```sh
gofmt -s -l .         # prints nothing
go mod tidy -diff
go vet ./... && go vet -tags contract ./...
go test -race ./...
```
