package usageping

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// exampleSource is a Source whose payload is the collector's documented
// example ping (testdata/collector-example.json, a copy of the block under
// "What a ping is" in gitstack-internal's
// docs/design/2026-11-21-usage-ping-service.md, which the collector's
// tests send).
func exampleSource() Source {
	return Source{
		InstanceID: func() string { return "0b6f6c1e-2a49-4d55-9f61-6f3c8a3f2d10" },
		Users:      count(4),
		Repos:      count(17),
		Clients: func(context.Context) (Clients, error) {
			return Clients{ClientVersions: map[string]int64{"0.13.0": 3, "0.12.4": 1}}, nil
		},
		Errors: func(context.Context) (Errors, error) {
			return Errors{HTTP5xx: 2, EmailFailures: 1, JobErrors: map[string]int64{"storage-check-all": 1}}, nil
		},
		Environment: func(context.Context) (Environment, error) {
			return Environment{OSArch: "linux/amd64", PostgresMajor: "17", Storage: "s3", Servers: 1}, nil
		},
		Activity: func(context.Context) (Activity, error) {
			return Activity{ActiveUsers: 3, Pushes: 41, ReviewsCreated: 12, ReviewsLanded: 9}, nil
		},
		Upgrade: func(context.Context) (Upgrade, error) {
			return Upgrade{SchemaVersion: "16.5.19", DaysSinceFirstBoot: 30}, nil
		},
	}
}

func setVersion(t *testing.T, v string) {
	t.Helper()
	old := buildinfo.Version
	buildinfo.Version = v
	t.Cleanup(func() { buildinfo.Version = old })
}

// The payload is the collector's example byte for byte: the same field
// names, kinds and order, so a ping this server sends is one the
// collector's tests take.
func TestBuildIsTheCollectorsExample(t *testing.T) {
	setVersion(t, "0.13.0")
	want, err := os.ReadFile("testdata/collector-example.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Build(t.Context(), exampleSource())
	if err != nil {
		t.Fatal(err)
	}
	if got := p.JSON() + "\n"; got != string(want) {
		t.Errorf("payload =\n%s\nwant the collector's example =\n%s", got, want)
	}
}

// With only the first four fields' sources (a group's func nil), or with a
// group that fails, the payload leaves that group out and still builds;
// the collector takes such a ping, since every field past users and repos
// is optional.
func TestBuildLeavesOutAGroupItCannotGather(t *testing.T) {
	logs := captureLog(t)
	src := Source{InstanceID: func() string { return "id-1" }, Users: count(3), Repos: count(5)}
	p, err := Build(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(p.JSON()), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got["instance_id"] != "id-1" || got["users"] != float64(3) || got["repos"] != float64(5) || got["version"] == "" {
		t.Errorf("payload = %s", p.JSON())
	}
	if !strings.Contains(p.JSON(), "\n  ") {
		t.Errorf("payload is not indented for reading: %s", p.JSON())
	}

	src = exampleSource()
	src.Environment = func(context.Context) (Environment, error) { return Environment{}, errors.New("no postgres") }
	p, err = Build(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.JSON(), "os_arch") || !strings.Contains(p.JSON(), "client_versions") {
		t.Errorf("payload with a failed environment group = %s", p.JSON())
	}
	if !strings.Contains(logs.String(), "group=environment") || !strings.Contains(logs.String(), "no postgres") {
		t.Errorf("log = %q; want the left-out group named", logs.String())
	}

	// Users and repos are the ping itself.
	src.Repos = func(context.Context) (int64, error) { return 0, errors.New("down") }
	if _, err := Build(t.Context(), src); err == nil {
		t.Error("Build without the repo count succeeded")
	}
}

// A group gathered with nothing in it still sends its maps as {}: the
// collector takes {} and refuses null.
func TestBuildSendsEmptyMapsNotNull(t *testing.T) {
	src := exampleSource()
	src.Clients = func(context.Context) (Clients, error) { return Clients{ClientVersions: map[string]int64{}}, nil }
	src.Errors = func(context.Context) (Errors, error) { return Errors{JobErrors: map[string]int64{}}, nil }
	p, err := Build(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(p)
	if !strings.Contains(string(body), `"client_versions":{}`) || !strings.Contains(string(body), `"job_errors_24h":{}`) || strings.Contains(string(body), "null") {
		t.Errorf("body = %s", body)
	}
}

// collector is an httptest stand-in for usage.alethi.dev: it records each
// request and answers with status.
type collector struct {
	mu       sync.Mutex
	requests []request
	status   int
	hang     chan struct{}
	srv      *httptest.Server
}

type request struct {
	method, path string
	header       http.Header
	body         []byte
}

func newCollector(t *testing.T, status int) *collector {
	t.Helper()
	c := &collector{status: status}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.requests = append(c.requests, request{r.Method, r.URL.Path, r.Header.Clone(), body})
		hang := c.hang
		c.mu.Unlock()
		if hang != nil {
			select {
			case <-hang:
			case <-r.Context().Done():
			}
			return
		}
		if c.status != http.StatusNoContent {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, `{"error":"bad_payload"}`)
			return
		}
		w.WriteHeader(c.status)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *collector) url() string { return c.srv.URL + "/v1/ping/gitstack" }

func (c *collector) got() []request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]request(nil), c.requests...)
}

var payload = Payload{InstanceID: "5f0c6a52-3f7e-4f8e-9d6b-1c2d3e4f5a6b", Version: "0.13.0", Users: 3, Repos: 5}

// A ping is one POST of exactly the payload, as JSON, with a User-Agent
// that names only the software; the collector's 204 is nil.
func TestSendPostsExactlyThePayload(t *testing.T) {
	c := newCollector(t, http.StatusNoContent)
	if err := Send(t.Context(), c.srv.Client(), c.url(), payload); err != nil {
		t.Fatalf("Send = %v", err)
	}
	got := c.got()
	if len(got) != 1 {
		t.Fatalf("collector saw %d requests; want 1", len(got))
	}
	r := got[0]
	if r.method != http.MethodPost || r.path != "/v1/ping/gitstack" {
		t.Errorf("request = %s %s", r.method, r.path)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if ua := r.header.Get("User-Agent"); ua != "gitstack/"+buildinfo.Version {
		t.Errorf("User-Agent = %q; want gitstack/<version>", ua)
	}
	for name := range r.header {
		switch name {
		case "Content-Type", "User-Agent", "Content-Length", "Accept-Encoding":
		default:
			t.Errorf("request carries header %s", name)
		}
	}
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(r.body))
	if err := dec.Decode(&fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"instance_id": payload.InstanceID, "version": "0.13.0", "users": float64(3), "repos": float64(5)}
	if !reflect.DeepEqual(fields, want) {
		t.Errorf("body = %s; want exactly %v", r.body, want)
	}

	// The full payload goes over the wire as the collector's example,
	// compacted.
	setVersion(t, "0.13.0")
	full, err := Build(t.Context(), exampleSource())
	if err != nil {
		t.Fatal(err)
	}
	if err := Send(t.Context(), c.srv.Client(), c.url(), full); err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile("testdata/collector-example.json")
	if err != nil {
		t.Fatal(err)
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, example); err != nil {
		t.Fatal(err)
	}
	if got := string(c.got()[1].body); got != compacted.String() {
		t.Errorf("body = %s\nwant     %s", got, compacted.String())
	}
}

// A refusal is an error naming the status and the collector's answer,
// after one request: Send does not retry.
func TestSendRefusedIsOneRequestAndAnError(t *testing.T) {
	c := newCollector(t, http.StatusBadRequest)
	err := Send(t.Context(), c.srv.Client(), c.url(), payload)
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "bad_payload") {
		t.Fatalf("Send = %v; want the 400 and its body", err)
	}
	if n := len(c.got()); n != 1 {
		t.Errorf("collector saw %d requests; want 1", n)
	}
}

// A collector that does not answer is given up on after the timeout, once.
func TestSendGivesUpAfterTheTimeout(t *testing.T) {
	old := sendTimeout
	sendTimeout = 100 * time.Millisecond
	t.Cleanup(func() { sendTimeout = old })
	c := newCollector(t, http.StatusNoContent)
	c.hang = make(chan struct{})
	t.Cleanup(func() { close(c.hang) })
	start := time.Now()
	err := Send(t.Context(), c.srv.Client(), c.url(), payload)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send = %v; want a deadline error", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Send took %v", d)
	}
	if n := len(c.got()); n != 1 {
		t.Errorf("collector saw %d requests; want 1", n)
	}
}

// A redirect is the collector's answer, not a second request elsewhere.
func TestSendDoesNotFollowARedirect(t *testing.T) {
	c := newCollector(t, http.StatusNoContent)
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, c.url(), http.StatusTemporaryRedirect)
	}))
	t.Cleanup(moved.Close)
	if err := Send(t.Context(), moved.Client(), moved.URL, payload); err == nil {
		t.Fatal("Send followed a redirect to success")
	}
	if n := len(c.got()); n != 0 {
		t.Errorf("the redirect's target saw %d requests", n)
	}
}
