package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestRefused(t *testing.T) {
	strict := CI{}
	private := CI{AllowPrivate: true}
	loop := CI{AllowPrivate: true, AllowLoopback: true}
	for addr, want := range map[string][3]string{
		"8.8.8.8":         {"", "", ""},
		"127.0.0.1":       {"loopback", "loopback", ""},
		"::1":             {"loopback", "loopback", ""},
		"10.1.2.3":        {"private", "", ""},
		"192.168.1.1":     {"private", "", ""},
		"100.64.1.1":      {"private", "", ""},
		"169.254.169.254": {"link-local", "link-local", "link-local"},
		"fd00:ec2::254":   {"metadata", "metadata", "metadata"},
		"0.0.0.0":         {"unroutable", "unroutable", "unroutable"},
		"::ffff:10.0.0.1": {"private", "", ""},
	} {
		ip := netip.MustParseAddr(addr)
		for i, c := range []CI{strict, private, loop} {
			if got := c.refused(ip); got != want[i] {
				t.Errorf("refused(%s) with config %d = %q, want %q", addr, i, got, want[i])
			}
		}
	}
}

func TestValidate(t *testing.T) {
	ctx := context.Background()
	got, err := CI{}.Validate(ctx, map[string]string{"url": " https://ci.example.com/gitstack "}, nil)
	if err != nil || got.RemoteID != "https://ci.example.com/gitstack" {
		t.Fatalf("Validate = %+v, %v", got, err)
	}
	for _, bad := range []string{"", "http://ci.example.com/x", "https://user:pw@ci.example.com/", "https://ci.example.com/#x", "https://127.0.0.1/x", "https://169.254.169.254/latest", "ftp://x"} {
		if _, err := (CI{}).Validate(ctx, map[string]string{"url": bad}, nil); err == nil {
			t.Errorf("Validate(%q) accepted", bad)
		}
	}
	if _, err := (CI{AllowLoopback: true}).Validate(ctx, map[string]string{"url": "http://127.0.0.1:9/x"}, nil); err != nil {
		t.Errorf("a loopback http URL beside dev login: %v", err)
	}
}

func integration(url string) connect.Integration {
	return connect.Integration{ID: "01HOOK", Kind: "webhook", Repo: registry.Repo{Namespace: "acme", Name: "site"},
		Settings: map[string]string{"url": url}, Secrets: map[string]string{connect.WebhookSecret: "whsec"}}
}

func TestRequestSignsAndPosts(t *testing.T) {
	var got Delivery
	var header http.Header
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		header = r.Header.Clone()
		_ = json.Unmarshal(body, &got)
		w.WriteHeader(202)
	}))
	t.Cleanup(srv.Close)
	now := time.Unix(1795300000, 0)
	ci := CI{PublicURL: "https://gitstack.test", AllowPrivate: true, AllowLoopback: true, Now: func() time.Time { return now }}
	sha := strings.Repeat("a", 40)
	run, err := ci.Request(context.Background(), integration(srv.URL+"/hook"),
		connect.Tip{SHA: sha, Event: "tag", Ref: "refs/tags/v1", Delivery: "01DELIVERY"})
	if err != nil {
		t.Fatal(err)
	}
	if run.ExternalID != "01DELIVERY" || got.Delivery != "01DELIVERY" || got.Event != "tag" || got.Ref != "refs/tags/v1" || got.SHA != sha ||
		got.Repo != "acme/site" || got.Integration != "01HOOK" || got.CloneURL != "https://gitstack.test/acme/site.git" {
		t.Fatalf("delivery = %+v (run %+v)", got, run)
	}
	sig := header.Get("X-GitStack-Signature")
	mac := hmac.New(sha256.New, []byte("whsec"))
	mac.Write([]byte("1795300000."))
	mac.Write(body)
	if sig != "t=1795300000,v1="+hex.EncodeToString(mac.Sum(nil)) || header.Get("X-GitStack-Delivery") != "01DELIVERY" {
		t.Fatalf("signature = %q", sig)
	}
	// A rerun is a new delivery naming the check.
	if _, err := ci.Rerun(context.Background(), integration(srv.URL+"/hook"), connect.Run{ExternalID: "01DELIVERY", CommitSHA: sha, CheckName: "test"}, true); err != nil {
		t.Fatal(err)
	}
	if got.Rerun != "test" || !got.FailedOnly || got.Delivery == "01DELIVERY" || got.Event != EventRerun {
		t.Fatalf("rerun delivery = %+v", got)
	}
	// A cancel is a new delivery naming the delivery whose build to stop.
	if _, err := ci.Cancel(context.Background(), integration(srv.URL+"/hook"), connect.Run{ExternalID: "01DELIVERY", CommitSHA: sha}); err != nil {
		t.Fatal(err)
	}
	if got.Event != EventCancel || got.Cancel != "01DELIVERY" || got.Delivery == "01DELIVERY" || got.SHA != sha ||
		header.Get("X-GitStack-Event") != EventCancel {
		t.Fatalf("cancel delivery = %+v", got)
	}
}

// A check request posts the envelope of the design doc, signed; its
// cancel is the same envelope with the event "cancel" and its own
// delivery id, and still goes nowhere GitStack never calls.
func TestRequestChecksSignsAndPosts(t *testing.T) {
	var raw map[string]any
	var header http.Header
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		header = r.Header.Clone()
		raw = map[string]any{}
		_ = json.Unmarshal(body, &raw)
		w.WriteHeader(204)
	}))
	t.Cleanup(srv.Close)
	now := time.Unix(1795300000, 0)
	ci := CI{PublicURL: "https://gitstack.test/", AllowPrivate: true, AllowLoopback: true, Now: func() time.Time { return now }}
	sha, base := strings.Repeat("c", 40), strings.Repeat("a", 40)
	req := connect.CheckRequest{ID: "01REQUEST", Delivery: "01DELIVERY",
		Target:   connect.Target{Kind: connect.TargetReview, Review: "R12", Base: base, SHA: sha, Stack: "dana/tagline"},
		Checks:   []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}, {Name: "lint"}},
		Deadline: time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)}
	run, err := ci.RequestChecks(context.Background(), integration(srv.URL+"/hook"), req)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"checks":[{"labels":["docs-only"],"name":"triage"},{"labels":[],"name":"lint"}],` +
		`"clone_url":"https://gitstack.test/acme/site.git","deadline":"2026-12-05T13:00:00Z","delivery":"01DELIVERY",` +
		`"event":"checks","repo":"acme/site","request":"01REQUEST",` +
		`"target":{"base":"` + base + `","kind":"review","review":"R12","sha":"` + sha + `","stack":"dana/tagline"}}`
	if got, _ := json.Marshal(raw); string(got) != want {
		t.Fatalf("envelope =\n%s\nwant\n%s", got, want)
	}
	if run.ExternalID != "01REQUEST" || run.CommitSHA != sha {
		t.Fatalf("run = %+v", run)
	}
	if header.Get("X-GitStack-Event") != "checks" || header.Get("X-GitStack-Delivery") != "01DELIVERY" ||
		header.Get("X-GitStack-Signature") != Sign(body, "whsec", now) {
		t.Fatalf("headers = %v", header)
	}
	req.Delivery = "01CANCEL"
	if err := ci.CancelChecks(context.Background(), integration(srv.URL+"/hook"), req, run); err != nil {
		t.Fatal(err)
	}
	if raw["event"] != "cancel" || raw["request"] != "01REQUEST" || raw["delivery"] != "01CANCEL" || header.Get("X-GitStack-Event") != "cancel" {
		t.Fatalf("cancel = %v", raw)
	}
	// The same SSRF rules: a loopback receiver is refused without the
	// operator's allowance.
	https := strings.Replace(srv.URL, "http://127.0.0.1", "https://localhost", 1)
	if _, err := (CI{AllowPrivate: true}).RequestChecks(context.Background(), integration(https+"/x"), req); !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("a loopback name = %v, want refused", err)
	}
}

func TestRequestFailures(t *testing.T) {
	status := 500
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	tip := connect.Tip{SHA: strings.Repeat("a", 40), Delivery: "d"}
	loop := CI{AllowPrivate: true, AllowLoopback: true}
	if _, err := loop.Request(context.Background(), integration(srv.URL+"/x"), tip); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("a 500 = %v", err)
	}
	if _, err := loop.Request(context.Background(), integration(srv.URL+"/redirect"), tip); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("a redirect = %v, want it refused, not followed", err)
	}
	// Without loopback, the dialer refuses the receiver after DNS: a name
	// that resolves to loopback (localhost) is refused the same way.
	https := strings.Replace(srv.URL, "http://127.0.0.1", "https://localhost", 1)
	if _, err := (CI{AllowPrivate: true}).Request(context.Background(), integration(https+"/x"), tip); err == nil || !errors.Is(err, ErrRefusedAddress) {
		t.Fatalf("a loopback name = %v, want refused", err)
	}
	in := integration(srv.URL + "/x")
	in.Secrets = nil
	var ce *connect.Error
	if _, err := loop.Request(context.Background(), in, tip); !errors.As(err, &ce) || !ce.Broken {
		t.Fatalf("no secret = %v", err)
	}
}

// A webhook integration is named by its URL's host: the path and query,
// which may carry a secret, never reach the people who read the repo.
func TestRemoteNameIsTheHost(t *testing.T) {
	for remote, want := range map[string]string{
		"https://ci.example.com/gitstack/T0K3N?key=s3cret": "ci.example.com",
		"https://ci.example.com:8443/hook":                 "ci.example.com:8443",
		"https://ci.example.com":                           "ci.example.com",
		"not a url\x7f":                                    "",
	} {
		if got := (CI{}).RemoteName(remote); got != want {
			t.Errorf("RemoteName(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestTestDeliverySignsAndAnswersTheStatus(t *testing.T) {
	var header http.Header
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		header = r.Header.Clone()
		w.WriteHeader(418)
	}))
	t.Cleanup(srv.Close)
	now := time.Unix(1795300000, 0)
	ci := CI{PublicURL: "https://gitstack.test/", AllowPrivate: true, AllowLoopback: true, Now: func() time.Time { return now }}
	status, err := ci.Test(context.Background(), integration(srv.URL+"/hook"), "01TEST")
	if err != nil || status != 418 {
		t.Fatalf("test = %d %v", status, err)
	}
	if string(body) != `{"delivery":"01TEST","event":"test","repo":"acme/site","clone_url":"https://gitstack.test/acme/site.git"}` {
		t.Fatalf("body = %s", body)
	}
	if header.Get("X-GitStack-Event") != "test" || header.Get("X-GitStack-Signature") != Sign(body, "whsec", now) {
		t.Fatalf("headers = %v", header)
	}
	if _, err := (CI{PublicURL: "https://gitstack.test/"}).Test(context.Background(), integration(srv.URL+"/hook"), "01TEST"); err == nil {
		t.Fatal("a loopback URL was not refused")
	}
}
