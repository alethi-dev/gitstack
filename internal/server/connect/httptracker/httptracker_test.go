package httptracker_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker/fakeadapter"
	"github.com/alethi-dev/gitstack/internal/server/connect/trackertest"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const secret = "whsec_test"

// service is the fake adapter as the conformance suite drives it.
type service struct{ fake *fakeadapter.Fake }

func (s service) Add(_ *testing.T, title string, state connect.State) string {
	return s.fake.Add(title, string(state))
}

func (s service) State(t *testing.T, key string) connect.State {
	iss, _, ok := s.fake.Issue(key)
	if !ok {
		t.Fatalf("the adapter has no issue %s", key)
	}
	return connect.State(iss.State)
}

func (s service) Comments(t *testing.T, key string) int {
	_, comments, ok := s.fake.Issue(key)
	if !ok {
		t.Fatalf("the adapter has no issue %s", key)
	}
	return len(comments)
}

// loopback is the tracker as a test server on this machine needs it.
func loopback() httptracker.Tracker {
	return httptracker.Tracker{PublicURL: "https://gitstack.test",
		Sender: webhook.Sender{AllowPrivate: true, AllowLoopback: true}}
}

func integration(url string) connect.Integration {
	return connect.Integration{ID: "01TRACKER", Kind: httptracker.Kind, Repo: registry.Repo{Namespace: "acme", Name: "site"},
		Settings: map[string]string{httptracker.SettingURL: url, httptracker.SettingName: "Linear", httptracker.SettingKeyPattern: fakeadapter.KeyPattern},
		Secrets:  map[string]string{connect.WebhookSecret: secret}}
}

func newFake(t *testing.T) (*fakeadapter.Fake, connect.Integration) {
	t.Helper()
	fake := fakeadapter.New(secret)
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return fake, integration(srv.URL)
}

func TestConformance(t *testing.T) {
	trackertest.Run(t, func(t *testing.T) trackertest.Fixture {
		fake, in := newFake(t)
		return trackertest.Fixture{
			Tracker: loopback(), In: in, Service: service{fake},
			Missing:  "999999",
			GoodKeys: []string{"1", "42", "4096"},
			BadKeys:  []string{"", "ENG-1", "1 2", "abc", " 1", strings.Repeat("1", 101)},
		}
	})
}

func TestValidate(t *testing.T) {
	ctx := context.Background()
	tr := httptracker.Tracker{}
	good := map[string]string{"name": " Linear ", "url": "https://tracker.example.com/gitstack", "key_pattern": "[0-9]+"}
	v, err := tr.Validate(ctx, good, nil)
	if err != nil || v.Settings["name"] != "Linear" || v.RemoteID != "https://tracker.example.com/gitstack" || v.Settings["key_pattern"] != "[0-9]+" {
		t.Fatalf("Validate = %+v, %v", v, err)
	}
	for field, bad := range map[string][]string{
		"name":        {"", strings.Repeat("x", 41)},
		"url":         {"", "http://tracker.example.com/x", "https://127.0.0.1/x", "https://169.254.169.254/", "https://u:p@tracker.example.com/"},
		"key_pattern": {"", "[0-9", "[0-9]*", "a|", strings.Repeat("a", 201)},
	} {
		for _, v := range bad {
			s := map[string]string{}
			for k, x := range good {
				s[k] = x
			}
			s[field] = v
			_, err := tr.Validate(ctx, s, nil)
			var ce *connect.Error
			if !errors.As(err, &ce) || ce.Field != field {
				t.Errorf("Validate with %s=%q = %v, want a refusal of %s", field, v, err, field)
			}
		}
	}
}

// Every call is a signed POST of the contract's JSON.
func TestCallsAreSignedJSON(t *testing.T) {
	var got []httptracker.Request
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !fakeadapter.Verify(r.Header.Get("X-GitStack-Signature"), body, secret, time.Now()) {
			t.Errorf("%s: the signature does not verify", r.Header.Get("X-GitStack-Event"))
		}
		var req httptracker.Request
		_ = json.Unmarshal(body, &req)
		got = append(got, req)
		headers = append(headers, r.Header.Clone())
		_, _ = w.Write([]byte(`{"issues":[]}`))
	}))
	t.Cleanup(srv.Close)
	tr, in := loopback(), integration(srv.URL)
	ctx := context.Background()
	if _, err := tr.List(ctx, in, connect.IssueQuery{State: connect.StateOpen, Title: "login", Limit: 500}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Link(ctx, in, "12", connect.Stack{Branch: "fix-login", ReviewID: "R7"}); err != nil {
		t.Fatal(err)
	}
	done := connect.Done{Branch: "fix-login", Landed: []connect.LandedReview{{ReviewID: "R7", CommitSHA: "0123456789abcdef"}}}
	if err := tr.Close(ctx, in, "12", done); err != nil {
		t.Fatal(err)
	}
	if err := tr.Close(ctx, in, "12", done); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("calls = %d, want 4", len(got))
	}
	list, link, closed, again := got[0], got[1], got[2], got[3]
	if list.Op != "list" || list.State != "open" || list.Title != "login" || list.Limit != httptracker.MaxLimit || list.Repo != "acme/site" {
		t.Errorf("list = %+v", list)
	}
	if link.Op != "link" || link.Key != "12" || link.Stack == nil || link.Stack.Branch != "fix-login" ||
		link.Stack.URL != "https://gitstack.test/acme/site/reviews/R7" {
		t.Errorf("link = %+v %+v", link, link.Stack)
	}
	if closed.Op != "close" || len(closed.Landed) != 1 || closed.Landed[0].Commit != "0123456789abcdef" ||
		closed.Landed[0].URL != "https://gitstack.test/acme/site/reviews/R7" || !strings.Contains(closed.Message, "R7 (01234567)") {
		t.Errorf("close = %+v", closed)
	}
	if again.Delivery != closed.Delivery || closed.Delivery == list.Delivery || closed.Delivery == link.Delivery {
		t.Errorf("deliveries: list %q link %q close %q again %q; a close keeps its id", list.Delivery, link.Delivery, closed.Delivery, again.Delivery)
	}
	if h := headers[2]; h.Get("X-GitStack-Event") != "close" || h.Get("X-GitStack-Delivery") != closed.Delivery || h.Get("Content-Type") != "application/json" {
		t.Errorf("close headers = %v", h)
	}
}

// What an adapter answers is checked: issues without a valid key, a title
// or a state are dropped, text is clipped, and a link that is not http
// or https is dropped.
func TestAnswersAreChecked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"issues":[
			{"key":"1","title":"good","state":"open","url":"javascript:alert(1)","labels":[{"name":"bug","color":"#D73A4A"},{"name":"x","color":"red"}]},
			{"key":"ENG-2","title":"bad key","state":"open"},
			{"key":"3","title":"","state":"open"},
			{"key":"4","title":"bad state","state":"doing"},
			{"key":"5","title":"` + strings.Repeat("long ", 100) + `","state":"closed","reason":"wontfix","url":"https://linear.app/x/5","comments":-4}
		],"next":"2","counts":{"open":-1,"closed":2}}`))
	}))
	t.Cleanup(srv.Close)
	page, err := loopback().List(context.Background(), integration(srv.URL), connect.IssueQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Issues) != 2 || page.Issues[0].Key != "1" || page.Issues[1].Key != "5" {
		t.Fatalf("issues = %+v", page.Issues)
	}
	a, b := page.Issues[0], page.Issues[1]
	if a.URL != "" || a.Labels[0].Color != "d73a4a" || a.Labels[1].Color != "" || a.Comments != -1 {
		t.Errorf("first = %+v", a)
	}
	if b.URL != "https://linear.app/x/5" || b.Reason != "" || len([]rune(b.Title)) > 300 || b.Comments != -1 {
		t.Errorf("second = %+v", b)
	}
	if page.Counts != nil || page.Next != "2" {
		t.Errorf("counts %+v next %q: negative counts are no counts", page.Counts, page.Next)
	}
}

func TestFailures(t *testing.T) {
	ctx := context.Background()
	fake, in := newFake(t)
	tr := loopback()
	key := fake.Add("one", "open")

	fake.Fail(http.StatusUnauthorized)
	var ce *connect.Error
	if err := tr.Close(ctx, in, key, connect.Done{Branch: "b"}); !errors.As(err, &ce) || !ce.Broken {
		t.Errorf("close on 401 = %v, want a broken refusal", err)
	}
	fake.Fail(http.StatusInternalServerError)
	if _, err := tr.List(ctx, in, connect.IssueQuery{}); err == nil || errors.As(err, &ce) {
		t.Errorf("list on 500 = %v, want a plain error", err)
	}
	fake.Fail(0)
	if err := tr.Close(ctx, in, "999", connect.Done{Branch: "b"}); !errors.Is(err, connect.ErrNoIssue) {
		t.Errorf("close of a missing issue = %v, want ErrNoIssue", err)
	}

	fake.Slow(httptracker.ReadTimeout + time.Second)
	start := time.Now()
	if _, err := tr.List(ctx, in, connect.IssueQuery{}); err == nil {
		t.Error("a slow list answered")
	}
	if d := time.Since(start); d > httptracker.ReadTimeout+500*time.Millisecond {
		t.Errorf("a slow list took %v, over the read timeout", d)
	}
	fake.Slow(0)

	in.Secrets = map[string]string{connect.WebhookSecret: "wrong"}
	if _, err := tr.Lookup(ctx, in, []string{key}); err == nil {
		t.Error("a lookup with the wrong secret answered")
	}
}

// The server's address rules hold: an adapter on this machine is refused
// unless the server allows loopback.
func TestRefusesLoopbackByDefault(t *testing.T) {
	_, in := newFake(t)
	tr := httptracker.New("https://gitstack.test", false, false)
	if _, err := tr.List(context.Background(), in, connect.IssueQuery{}); err == nil {
		t.Fatal("listed from a loopback adapter")
	}
}

func TestSourceLabel(t *testing.T) {
	in := integration("https://x")
	if got := (httptracker.Tracker{}).SourceLabel(in); got != "Linear" {
		t.Errorf("SourceLabel = %q", got)
	}
}
