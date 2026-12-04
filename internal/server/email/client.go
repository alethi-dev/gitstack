// Package email is GitStack's outbound-email capability: a minimal Resend
// client (one HTTPS POST, no SDK) plus the rendered transactional emails the
// server sends: the invite, and the account notices (notice.go).
//
// Two invariants callers can rely on:
//
//   - Dev mode: with no API key configured, Send logs the rendered email at
//     info level and reports success, so every flow that sends email stays
//     fully testable locally with zero configuration.
//   - The API key is a secret. It is attached to requests as a bearer token
//     and never appears in logs or error strings.
package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
)

const (
	resendEndpoint = "https://api.resend.com/emails"

	defaultMaxAttempts = 3
	defaultBackoffBase = 500 * time.Millisecond
	defaultHTTPTimeout = 15 * time.Second

	// maxErrorBody bounds how much of an error response we read back for
	// diagnostics.
	maxErrorBody = 8 * 1024

	// maxIdempotencyKey is the longest Idempotency-Key Resend takes.
	maxIdempotencyKey = 256
)

// Client sends email through Resend. The zero value is not usable; construct
// with New. A Client with an empty API key is a valid log-only client.
type Client struct {
	apiKey      string
	from        string
	replyTo     string
	endpoint    string
	httpClient  *http.Client
	maxAttempts int
	backoffBase time.Duration
}

// Option customizes a Client (primarily for tests).
type Option func(*Client)

// WithEndpoint overrides the Resend API endpoint (tests point it at an
// httptest server).
func WithEndpoint(url string) Option { return func(c *Client) { c.endpoint = url } }

// WithReplyTo sets the Reply-To every message carries (Resend's
// reply_to); "" sends none, so replies go to the sender.
func WithReplyTo(addr string) Option { return func(c *Client) { c.replyTo = strings.TrimSpace(addr) } }

// WithMaxAttempts sets the total number of send attempts (1 = no retries).
func WithMaxAttempts(n int) Option {
	return func(c *Client) {
		if n > 0 {
			c.maxAttempts = n
		}
	}
}

// WithBackoffBase sets the delay before the first retry; each subsequent
// retry doubles it.
func WithBackoffBase(d time.Duration) Option {
	return func(c *Client) {
		if d >= 0 {
			c.backoffBase = d
		}
	}
}

// New builds a Client. apiKey may be empty, which selects log-only dev mode:
// Send logs the rendered email instead of calling Resend. from is the RFC
// 5322 sender (e.g. `GitStack <notifications@gitstack.sh>`).
func New(apiKey, from string, opts ...Option) *Client {
	c := &Client{
		apiKey:      strings.TrimSpace(apiKey),
		from:        strings.TrimSpace(from),
		endpoint:    resendEndpoint,
		httpClient:  &http.Client{Timeout: defaultHTTPTimeout, Transport: otelhttp.NewTransport(http.DefaultTransport)},
		maxAttempts: defaultMaxAttempts,
		backoffBase: defaultBackoffBase,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Enabled reports whether real sending is configured (an API key is set).
// False means Send operates in log-only dev mode: sends succeed (and done
// callbacks receive nil) without any mail going out, so callers persisting
// a "sent" delivery status must gate it on Enabled().
func (c *Client) Enabled() bool { return c.apiKey != "" }

// Message is one email: a recipient plus subject and both body parts. HTML
// and Text are sent together as multipart alternatives.
type Message struct {
	To      string
	Subject string
	HTML    string
	Text    string
	// IdempotencyKey, when set, is sent as Resend's Idempotency-Key
	// header: Resend sends one email for every request with the same key
	// within 24 hours, so a retry after a lost answer or a crash mid-send
	// does not send it twice. At most 256 characters.
	IdempotencyKey string
}

func (m Message) validate() error {
	if strings.TrimSpace(m.To) == "" {
		return fmt.Errorf("email: message has no recipient")
	}
	if strings.TrimSpace(m.Subject) == "" {
		return fmt.Errorf("email: message has no subject")
	}
	if len(m.IdempotencyKey) > maxIdempotencyKey {
		return fmt.Errorf("email: idempotency key longer than %d characters", maxIdempotencyKey)
	}
	return nil
}

// Send delivers msg via Resend, retrying transient failures (network errors,
// HTTP 429 and 5xx) with exponential backoff up to the configured attempt
// budget. Permanent rejections (other 4xx) fail immediately. With no API key
// configured it logs the rendered email and returns nil. A send that
// fails counts once in the usage ping's email failures (errcount), however
// many attempts it made.
func (c *Client) Send(ctx context.Context, msg Message) error {
	err := c.send(ctx, msg)
	if err != nil {
		errcount.Add(errcount.EmailFailed)
	}
	return err
}

func (c *Client) send(ctx context.Context, msg Message) error {
	if err := msg.validate(); err != nil {
		return err
	}
	if !c.Enabled() {
		// Dev mode: no key, no send. Log the text part (it carries every
		// dynamic value, including the invite link) so local flows are
		// verifiable from the server log.
		log.InfoContext(ctx, "email: GITSTACK_RESEND_API_KEY unset; logging email instead of sending",
			"to", msg.To,
			"from", c.from,
			"reply_to", c.replyTo,
			"subject", msg.Subject,
			"text", msg.Text,
		)
		return nil
	}
	var lastErr error
	for attempt := 1; attempt <= c.maxAttempts; attempt++ {
		if attempt > 1 {
			if err := sleepCtx(ctx, c.backoffDelay(attempt-1)); err != nil {
				return fmt.Errorf("email: send aborted while waiting to retry: %w (last attempt: %v)", err, lastErr)
			}
		}
		err := c.post(ctx, msg)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryable(err) {
			return err
		}
	}
	return fmt.Errorf("email: send failed after %d attempts: %w", c.maxAttempts, lastErr)
}

// backoffDelay returns the wait before retry number n (1-based): base,
// 2*base, 4*base, ...
func (c *Client) backoffDelay(n int) time.Duration {
	d := c.backoffBase
	for i := 1; i < n; i++ {
		d *= 2
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// apiError is a non-2xx response from Resend. The API key never appears in
// it: Status and Detail come from the response, not the request.
type apiError struct {
	Status int
	Detail string
}

func (e *apiError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("email: resend returned status %d", e.Status)
	}
	return fmt.Sprintf("email: resend returned status %d: %s", e.Status, e.Detail)
}

// retryable classifies an attempt failure. Network/transport errors, 429,
// and 5xx are transient; any other API status is a permanent rejection
// (bad payload, bad key, unverified domain) that retrying cannot fix.
func retryable(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status == http.StatusTooManyRequests || ae.Status >= 500
	}
	return true
}

// IsPermanent reports whether err from Send is a rejection that sending
// again cannot fix (a 4xx other than 429), as opposed to a network error or
// an outage worth retrying later.
func IsPermanent(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && !retryable(err)
}

func (c *Client) post(ctx context.Context, msg Message) error {
	payload, err := json.Marshal(struct {
		From    string   `json:"from"`
		To      []string `json:"to"`
		Subject string   `json:"subject"`
		ReplyTo string   `json:"reply_to,omitempty"`
		HTML    string   `json:"html,omitempty"`
		Text    string   `json:"text,omitempty"`
	}{
		From:    c.from,
		ReplyTo: c.replyTo,
		To:      []string{msg.To},
		Subject: msg.Subject,
		HTML:    msg.HTML,
		Text:    msg.Text,
	})
	if err != nil {
		return fmt.Errorf("email: marshal resend payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("email: build resend request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	if msg.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", msg.IdempotencyKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("email: resend request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return &apiError{Status: resp.StatusCode, Detail: readErrorDetail(resp.Body)}
}

// readErrorDetail extracts Resend's error message ({"message": "..."}) from
// an error response, falling back to empty on anything unparseable.
func readErrorDetail(r io.Reader) string {
	body, err := io.ReadAll(io.LimitReader(r, maxErrorBody))
	if err != nil {
		return ""
	}
	var out struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return ""
	}
	return out.Message
}
