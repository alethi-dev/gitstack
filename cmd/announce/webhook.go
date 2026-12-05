package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter is the longest a rate limit is waited out before the post
// gives up.
const maxRetryAfter = time.Minute

// serverErrorWait is the pause before a post that got a 5xx is tried again.
const serverErrorWait = 2 * time.Second

// Webhook posts messages to one Discord webhook.
type Webhook struct {
	// URL is the webhook's URL. It is a secret: errors never include it.
	URL    string
	Client *http.Client
	// Sleep waits d, or until ctx is done; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Post sends p. A 429 is tried once more after the wait Discord asks for,
// and a 5xx once more after a short pause; anything else that is not a
// 2xx fails with Discord's answer.
func (w Webhook) Post(ctx context.Context, p Payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		status, header, answer, err := w.send(ctx, body)
		if err != nil {
			return err
		}
		if status/100 == 2 {
			return nil
		}
		failure := fmt.Errorf("the webhook answered %d: %s", status, clip(answer))
		if attempt == 2 {
			return failure
		}
		var wait time.Duration
		switch {
		case status == http.StatusTooManyRequests:
			wait = retryAfter(header, answer)
			if wait > maxRetryAfter {
				return fmt.Errorf("%w (rate limited for %s; try again later)", failure, wait.Round(time.Second))
			}
		case status >= 500:
			wait = serverErrorWait
		default:
			return failure
		}
		if err := w.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (w Webhook) send(ctx context.Context, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		// The parse error quotes the URL; say only that it is wrong.
		return 0, nil, nil, errors.New("the webhook URL is not a valid URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitStack-announce")
	resp, err := w.Client.Do(req)
	if err != nil {
		// A url.Error names the URL, which holds the webhook's token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, nil, fmt.Errorf("posting to the webhook: %w", err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, resp.Header, answer, nil
}

// retryAfter is how long a 429 asks to wait: the body's retry_after, in
// seconds, else the Retry-After header, else a second.
func retryAfter(h http.Header, body []byte) time.Duration {
	var rl struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if json.Unmarshal(body, &rl) == nil && rl.RetryAfter > 0 {
		return time.Duration(rl.RetryAfter * float64(time.Second))
	}
	if s, err := strconv.ParseFloat(h.Get("Retry-After"), 64); err == nil && s > 0 {
		return time.Duration(s * float64(time.Second))
	}
	return time.Second
}

// clip shortens Discord's answer for an error message.
func clip(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	if s == "" {
		s = "(no body)"
	}
	return s
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
