package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// signupRatePrefix starts the Upstash counter of one client's signups in
// one clock hour; the client's IP and the hour follow it.
const signupRatePrefix = "gitstack-signup-rate:"

// signupRateLimit is how many signups one client gets an hour.
const signupRateLimit = 5

// emailList is one of the email lists a signup form adds to: the Upstash
// set of its addresses, the Upstash hash from an address to the form it
// first signed up from ("blog:<slug>", "login"), and the analytics event a
// signup fires. HSETNX keeps the first source, so signing up again from
// another page never rewrites it.
type emailList struct {
	set, sources, event string
}

// emailLists are the lists by the name a form gives in its "list" field:
// the /login waitlist, for when hosted signups are closed, and the blog's
// subscribers, who get new posts. They are separate so either can be
// emailed without the other.
var emailLists = map[string]emailList{
	"waitlist":    {set: "gitstack-waitlist", sources: "gitstack-waitlist-source", event: "waitlist_joined"},
	"subscribers": {set: "gitstack-subscribers", sources: "gitstack-subscriber-source", event: "blog_subscribed"},
}

var (
	waitlistEmailRE = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	// waitlistSourceRE is a source the list records: a short lowercase
	// label such as "blog:the-rest-of-us". Anything else is dropped, and
	// the address is still added.
	waitlistSourceRE = regexp.MustCompile(`^[a-z0-9][a-z0-9:._/-]{0,79}$`)

	// minSignupTime is the least time a person takes from opening a page
	// to sending its signup form: reading the page, then typing or
	// autofilling an address. A faster send is a bot.
	minSignupTime = 2 * time.Second

	errWaitlistNotConfigured = errors.New("waitlist not configured")
	errWaitlistUnavailable   = errors.New("waitlist unavailable")
)

// signupAllowed counts a signup against its client's limit of
// signupRateLimit an hour and reports whether it is within it. The count
// lives in Upstash, so a deploy doesn't reset it and every server shares
// it. Each clock hour has its own key, so one that never got its expiry
// only holds a single hour's count.
func signupAllowed(ctx context.Context, ip string, now time.Time) (bool, error) {
	key := fmt.Sprintf("%s%s:%d", signupRatePrefix, ip, now.Unix()/3600)
	res, err := upstashCommand(ctx, "INCR", key)
	if err != nil {
		return false, err
	}
	var n int64
	if err := json.Unmarshal(res, &n); err != nil {
		return false, fmt.Errorf("decode upstash INCR result: %w", err)
	}
	if n == 1 {
		// Two hours outlives the hour the key counts.
		if _, err := upstashCommand(ctx, "EXPIRE", key, "7200"); err != nil {
			log.WarnContext(ctx, "email signup rate key has no expiry", "err", err)
		}
	}
	return n <= signupRateLimit, nil
}

func (s *Server) handleMarketingSubscribe(w http.ResponseWriter, r *http.Request) {
	writeMarketingCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeMarketingError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	// Rate-limited callers get a fake success: we report 200 without
	// writing so an abuser can't tell whether they tripped the limit.
	// Legitimate visitors sign up once and never hit this; the only
	// downside is that hammering the form from one IP looks like it
	// succeeded. This is deliberate — do not "fix" it to return an error.
	allowed, err := signupAllowed(r.Context(), clientip.RateKey(r), time.Now())
	if err != nil {
		// Counting failed, so Upstash is likely down and the signup will
		// fail at its own write; let it through to get that error.
		log.WarnContext(r.Context(), "email signup rate limit unchecked", "err", err)
		allowed = true
	}
	if !allowed {
		writeMarketingSuccess(w)
		return
	}

	var body struct {
		Email string `json:"email"`
		// List names the list in emailLists the form adds to.
		List string `json:"list"`
		// Source is the form the address came from, optional.
		Source string `json:"source"`
		// Website is a honeypot: a field people never see, which a bot
		// filling in every input fills too.
		Website string `json:"website"`
		// Elapsed is how long the page was open before the form was sent,
		// in milliseconds, measured by the browser so clock skew between
		// it and the server doesn't matter.
		Elapsed *int64 `json:"elapsed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&body); err != nil {
		writeMarketingError(w, http.StatusBadRequest, "Invalid email address.")
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if email == "" || !waitlistEmailRE.MatchString(email) {
		writeMarketingError(w, http.StatusBadRequest, "Invalid email address.")
		return
	}

	list, ok := emailLists[body.List]
	if !ok {
		// Every form names its list, so a request without one came from a
		// page served before lists existed.
		writeMarketingError(w, http.StatusBadRequest, "Please reload the page and try again.")
		return
	}
	if body.Elapsed == nil {
		// subscribe.js always sends it, so its absence means the request
		// didn't come from the page, or came from one served before the
		// field existed; a person is asked to reload.
		writeMarketingError(w, http.StatusBadRequest, "Please reload the page and try again.")
		return
	}
	// A filled honeypot, or a form sent faster than a person could reach
	// it, is a bot. Like a rate-limited signup it gets the normal success
	// response and is dropped, so the bot learns nothing.
	if body.Website != "" || time.Duration(*body.Elapsed)*time.Millisecond < minSignupTime {
		log.InfoContext(r.Context(), "email signup dropped as a likely bot",
			"list", body.List, "honeypot", body.Website != "", "elapsed_ms", *body.Elapsed)
		writeMarketingSuccess(w)
		return
	}

	source := strings.ToLower(strings.TrimSpace(body.Source))
	if !waitlistSourceRE.MatchString(source) {
		source = ""
	}

	if _, err := upstashCommand(r.Context(), "SADD", list.set, email); err != nil {
		// One opaque 503 reaches the client, but log the real cause so a
		// failing waitlist is diagnosable: missing config
		// (errWaitlistNotConfigured) reads differently from an Upstash
		// rejection or a network error.
		log.ErrorContext(r.Context(), "email signup failed", "err", err, "list", body.List)
		writeMarketingError(w, http.StatusServiceUnavailable, "Email signup is temporarily unavailable. Try again later.")
		return
	}
	if source != "" {
		// The address is on the list by now; a failure here loses only
		// where it came from, so the signup still succeeds.
		if _, err := upstashCommand(r.Context(), "HSETNX", list.sources, email, source); err != nil {
			log.WarnContext(r.Context(), "email signup source not recorded", "err", err, "list", body.List, "source", source)
		}
	}
	// The email doubles as the distinct ID: it is the only identity an
	// anonymous subscriber has, and PostHog can merge it with the account
	// person later. SADD is idempotent, so a re-subscribe just re-fires
	// the event on the same person.
	s.analytics.Capture(email, list.event, signupProps(r, email, source))
	writeMarketingSuccess(w)
}

// signupProps builds a signup event's properties. Attribution
// comes from the Referer header: the subscribe POST is same-origin, so it
// carries the landing-page URL — including any utm_* query params the
// visitor arrived with, since the site never strips them from the URL bar.
// source is the form's own label ("" for none).
func signupProps(r *http.Request, email, source string) map[string]any {
	props := map[string]any{"email": email}
	if source != "" {
		props["source"] = source
	}
	ref := r.Referer()
	if ref == "" {
		return props
	}
	props["page"] = ref
	u, err := url.Parse(ref)
	if err != nil {
		return props
	}
	for k, v := range analytics.UTMParams(u.Query()) {
		props[k] = v
	}
	return props
}

func writeMarketingCORS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	origin := r.Header.Get("Origin")
	if origin == "" {
		return
	}
	u, err := url.Parse(origin)
	if err != nil {
		return
	}
	if u.Host == r.Host || u.Host == "gitstack.sh" || u.Host == "www.gitstack.sh" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}

func writeMarketingSuccess(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

func writeMarketingError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// upstashCommand runs one Redis command (its name and arguments) through
// Upstash's REST API and returns the command's result.
func upstashCommand(ctx context.Context, args ...string) (json.RawMessage, error) {
	restURL := strings.TrimRight(os.Getenv("UPSTASH_REDIS_REST_URL"), "/")
	token := os.Getenv("UPSTASH_REDIS_REST_TOKEN")
	if restURL == "" || token == "" {
		return nil, errWaitlistNotConfigured
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("marshal upstash payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, restURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build upstash request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstash request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: upstash returned status %d", errWaitlistUnavailable, resp.StatusCode)
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode upstash response: %w", err)
	}
	if out.Error != "" {
		return nil, fmt.Errorf("%w: %s", errWaitlistUnavailable, out.Error)
	}
	return out.Result, nil
}
