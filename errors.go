package courier

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Sentinels for errors.Is. An *Error matches the one its status or code
// names; check details with errors.As.
var (
	// ErrSuppressed: every recipient of a send is suppressed (422
	// "suppressed"); Error.Suppressed lists them. A send with any other
	// recipient succeeds, each suppressed one with status "suppressed".
	ErrSuppressed = errors.New("courier: every recipient is suppressed")
	// ErrUnauthorized: a missing, malformed, invalid or revoked key (401).
	ErrUnauthorized = errors.New("courier: unauthorized")
	// ErrRateLimited: the app's per-minute limit ("rate_limited", after the
	// client's retries) or its daily limit ("daily_limit", not retried): 429.
	ErrRateLimited = errors.New("courier: rate limited")
	// ErrValidation: the request was refused as invalid (400, 413, or a
	// 422 other than "suppressed": a bad field, an unpublished template,
	// an unverified domain, ...). Error.Code says which.
	ErrValidation = errors.New("courier: invalid request")
)

// Error is a refusal from Courier: {"error": {"code", "message", "doc"}}.
type Error struct {
	// Status is the HTTP status.
	Status int
	// Code is the stable machine code, e.g. "suppressed", "rate_limited",
	// "domain_not_verified" (see the API's OpenAPI description).
	Code    string
	Message string
	// Doc links the docs page explaining Code.
	Doc string
	// RequestID is the answer's X-Request-Id: quote it when reporting.
	RequestID string
	// Suppressed and BatchID are set for ErrSuppressed: which addresses and
	// why, and the batch their suppressed messages were recorded under.
	Suppressed []SuppressedAddress
	BatchID    string
}

// SuppressedAddress is one suppressed recipient and the suppression's
// reason: bounce, complaint, unsubscribe, manual or import.
type SuppressedAddress struct {
	Email  string `json:"email"`
	Reason string `json:"reason"`
}

func (e *Error) Error() string {
	s := fmt.Sprintf("courier: %d %s: %s", e.Status, e.Code, e.Message)
	if e.RequestID != "" {
		s += " (request " + e.RequestID + ")"
	}
	return s
}

// Is matches the sentinels.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrSuppressed:
		return e.Code == "suppressed"
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrRateLimited:
		return e.Status == http.StatusTooManyRequests
	case ErrValidation:
		return e.Status == http.StatusBadRequest || e.Status == http.StatusRequestEntityTooLarge ||
			(e.Status == http.StatusUnprocessableEntity && e.Code != "suppressed")
	}
	return false
}

// errorFrom reads an error answer; a body that isn't the envelope (a proxy's
// page) still gives an *Error with the status.
func errorFrom(res *http.Response, body []byte) *Error {
	e := &Error{Status: res.StatusCode, RequestID: res.Header.Get("X-Request-Id")}
	var env struct {
		Error struct {
			Code       string              `json:"code"`
			Message    string              `json:"message"`
			Doc        string              `json:"doc"`
			Suppressed []SuppressedAddress `json:"suppressed"`
			BatchID    string              `json:"batch_id"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil && env.Error.Code != "" {
		e.Code, e.Message, e.Doc = env.Error.Code, env.Error.Message, env.Error.Doc
		e.Suppressed, e.BatchID = env.Error.Suppressed, env.Error.BatchID
		return e
	}
	e.Code = "http_" + fmt.Sprint(res.StatusCode)
	e.Message = strings.TrimSpace(string(body))
	if len(e.Message) > 200 {
		e.Message = e.Message[:200]
	}
	if e.Message == "" {
		e.Message = http.StatusText(res.StatusCode)
	}
	return e
}
