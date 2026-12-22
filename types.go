package courier

import (
	"encoding/json"
	"net/mail"
	"time"
)

// Recipient is one addressee. Data, Subject, Headers and Metadata override
// the message's for this recipient (spec: Recipient).
type Recipient struct {
	Email    string            `json:"email"`
	Name     string            `json:"name,omitempty"`
	Data     map[string]any    `json:"data,omitempty"`
	Subject  string            `json:"subject,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Metadata map[string]any    `json:"metadata,omitempty"`
}

// To makes recipients from addresses: "sam@example.com" or
// "Sam <sam@example.com>".
func To(addresses ...string) []Recipient {
	out := make([]Recipient, 0, len(addresses))
	for _, a := range addresses {
		if p, err := mail.ParseAddress(a); err == nil {
			out = append(out, Recipient{Email: p.Address, Name: p.Name})
			continue
		}
		out = append(out, Recipient{Email: a})
	}
	return out
}

// Personalization is a group of recipients sharing data, subject, headers
// and metadata, for SendMany (spec: Personalization).
type Personalization struct {
	To       []Recipient       `json:"to"`
	Data     map[string]any    `json:"data,omitempty"`
	Subject  string            `json:"subject,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Metadata map[string]any    `json:"metadata,omitempty"`
}

// Attachment is a file; Content is base64. Attachments total at most 20 MB
// decoded (spec: Attachment).
type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Content     string `json:"content"`
	// ContentID makes an inline image, referenced as cid:<ContentID>.
	ContentID string `json:"content_id,omitempty"`
	Inline    bool   `json:"inline,omitempty"`
}

// Message is one send (spec: SendRequest). Content is HTML and/or Text, or
// a Template; Subject, HTML and Text are rendered with Data.
type Message struct {
	// From is on a domain granted to the app; empty uses the app's
	// default_from.
	From     string      `json:"from,omitempty"`
	FromName string      `json:"from_name,omitempty"`
	To       []Recipient `json:"to,omitempty"`
	Subject  string      `json:"subject,omitempty"`
	HTML     string      `json:"html,omitempty"`
	Text     string      `json:"text,omitempty"`
	// Template is a template slug; it replaces HTML and Text. Version 0 is
	// the published version.
	Template string         `json:"template,omitempty"`
	Version  int            `json:"version,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
	// Group is an unsubscribe group slug (default: the template's).
	Group    string            `json:"group,omitempty"`
	ReplyTo  string            `json:"reply_to,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
	Metadata map[string]any    `json:"metadata,omitempty"`
	// SendAt schedules the send, up to 72 hours ahead.
	SendAt      *time.Time   `json:"send_at,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	// Sandbox validates and records without sending: messages end
	// "shadowed".
	Sandbox bool `json:"sandbox,omitempty"`
	// TODO(APL-892 C2): Tracking *Tracking `json:"tracking,omitempty"`, the
	// per-send {opens, clicks} override, once courier-api#13 merges and
	// the spec carries it.

	// Personalizations is set by SendMany.
	Personalizations []Personalization `json:"personalizations,omitempty"`

	// IdempotencyKey identifies the send: a retry with the same key gets
	// the first answer back for 24 hours. Empty generates one per call,
	// reused across that call's retries.
	IdempotencyKey string `json:"-"`
}

// Recipient statuses in a SendResult.
const (
	StatusQueued     = "queued"
	StatusSuppressed = "suppressed"
	StatusShadowed   = "shadowed"
	StatusCaptured   = "captured"
	StatusRejected   = "rejected"
)

// SentMessage is one recipient's outcome (spec: SentMessage). ID is empty
// for a rejected recipient (not an address: nothing recorded).
type SentMessage struct {
	ID     string `json:"id,omitempty"`
	To     string `json:"to"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// SendResult is a send's answer (spec: SendResult).
type SendResult struct {
	BatchID  string        `json:"batch_id"`
	Messages []SentMessage `json:"messages"`
}

// Validation is Validate's answer (spec: Validation). Result is valid,
// risky or invalid.
type Validation struct {
	Email      string `json:"email"`
	Result     string `json:"result"`
	Reason     string `json:"reason,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
	Suppressed bool   `json:"suppressed"`
	Disposable bool   `json:"disposable"`
	MX         bool   `json:"mx"`
}

// App is the app a key acts on (spec: App).
type App struct {
	ID             int64     `json:"id"`
	OrgID          int64     `json:"org_id"`
	Slug           string    `json:"slug"`
	Name           string    `json:"name"`
	Mode           string    `json:"mode"`
	PausedReason   *string   `json:"paused_reason"`
	DefaultFrom    *string   `json:"default_from"`
	TrackingOpens  bool      `json:"tracking_opens"`
	TrackingClicks bool      `json:"tracking_clicks"`
	DailyLimit     int       `json:"daily_limit"`
	MinuteLimit    int       `json:"minute_limit"`
	CreatedAt      time.Time `json:"created_at"`
}

// EventData is a delivery event (spec: Event): delivered, deferred,
// bounced, expired, failed or complained.
type EventData struct {
	ID             string    `json:"id"`
	MessageID      *string   `json:"message_id"`
	Type           string    `json:"type"`
	Recipient      *string   `json:"recipient"`
	Code           *int      `json:"code"`
	EnhancedCode   *string   `json:"enhanced_code"`
	Detail         *string   `json:"detail"`
	MX             *string   `json:"mx"`
	Classification *string   `json:"classification"`
	OccurredAt     time.Time `json:"occurred_at"`
}

// MessageRecord is a stored message (spec: Message): one recipient's.
type MessageRecord struct {
	ID              string          `json:"id"`
	AppID           int64           `json:"app_id"`
	App             string          `json:"app,omitempty"`
	BatchID         string          `json:"batch_id"`
	From            string          `json:"from"`
	To              string          `json:"to"`
	Subject         string          `json:"subject"`
	TemplateID      *int64          `json:"template_id"`
	TemplateVersion *int            `json:"template_version"`
	GroupID         *int64          `json:"group_id"`
	Tags            []string        `json:"tags"`
	Metadata        json.RawMessage `json:"metadata"`
	Status          string          `json:"status"`
	StatusDetail    *string         `json:"status_detail"`
	Source          string          `json:"source"`
	SendAt          time.Time       `json:"send_at"`
	InjectedAt      *time.Time      `json:"injected_at"`
	DeliveredAt     *time.Time      `json:"delivered_at"`
	CreatedAt       time.Time       `json:"created_at"`
	Events          []EventData     `json:"events,omitempty"`
	Body            *Body           `json:"body,omitempty"`
}

// Body is a message's rendered content, kept 30 days (spec: Body).
type Body struct {
	FromName    string            `json:"from_name,omitempty"`
	ToName      string            `json:"to_name,omitempty"`
	ReplyTo     string            `json:"reply_to,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	HTML        string            `json:"html,omitempty"`
	Text        string            `json:"text,omitempty"`
	Attachments []Attachment      `json:"attachments,omitempty"`
}
