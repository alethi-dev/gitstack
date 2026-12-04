package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestSignupProps(t *testing.T) {
	t.Parallel()
	req := func(referer string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/subscribe", nil)
		if referer != "" {
			r.Header.Set("Referer", referer)
		}
		return r
	}

	for name, tc := range map[string]struct {
		referer string
		source  string
		want    map[string]any
	}{
		"no referer": {
			referer: "",
			want:    map[string]any{"email": "a@b.co"},
		},
		"source": {
			referer: "https://gitstack.sh/blog/post",
			source:  "blog:post",
			want:    map[string]any{"email": "a@b.co", "page": "https://gitstack.sh/blog/post", "source": "blog:post"},
		},
		"referer without utm": {
			referer: "https://gitstack.sh/",
			want:    map[string]any{"email": "a@b.co", "page": "https://gitstack.sh/"},
		},
		"referer with utm params": {
			referer: "https://gitstack.sh/?utm_source=hn&utm_campaign=launch&x=1",
			want: map[string]any{
				"email":        "a@b.co",
				"page":         "https://gitstack.sh/?utm_source=hn&utm_campaign=launch&x=1",
				"utm_source":   "hn",
				"utm_campaign": "launch",
			},
		},
	} {
		if got := signupProps(req(tc.referer), "a@b.co", tc.source); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: signupProps = %#v, want %#v", name, got, tc.want)
		}
	}
}

// fakeUpstash is Upstash's REST API: it records each command it is sent,
// fails the ones named in fail, and counts INCR per key.
type fakeUpstash struct {
	mu     sync.Mutex
	cmds   [][]string
	fail   map[string]bool
	counts map[string]int
}

func (f *fakeUpstash) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var cmd []string
	if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil || len(cmd) == 0 {
		http.Error(w, "bad command", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, cmd)
	if f.fail[cmd[0]] {
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "ERR test"})
		return
	}
	result := 1
	if cmd[0] == "INCR" && len(cmd) == 2 {
		if f.counts == nil {
			f.counts = map[string]int{}
		}
		f.counts[cmd[1]]++
		result = f.counts[cmd[1]]
	}
	_ = json.NewEncoder(w).Encode(map[string]int{"result": result})
}

// listCmds is the commands that write an email list, leaving out the rate
// limit's INCR and EXPIRE.
func listCmds(cmds [][]string) [][]string {
	var out [][]string
	for _, c := range cmds {
		if c[0] != "INCR" && c[0] != "EXPIRE" {
			out = append(out, c)
		}
	}
	return out
}

// TestMarketingSubscribeLists: the address goes into the set of the list
// the form names, and a valid source is recorded beside it in that list's
// source hash. A missing or malformed source, or a failure to record it,
// still adds the address; a missing or unknown list adds nothing, as does a
// signup the bot checks catch (a filled honeypot, a form sent too fast),
// which still answers 200.
func TestMarketingSubscribeLists(t *testing.T) {
	for name, tc := range map[string]struct {
		ip     string // each case its own client, so none nears the limit
		body   string
		fail   map[string]bool
		status int
		want   [][]string
	}{
		"blog subscriber": {
			ip:   "198.51.100.11",
			body: `{"email":" A@B.co ","list":"subscribers","source":"blog:the-rest-of-us","elapsed":5000}`,
			want: [][]string{
				{"SADD", "gitstack-subscribers", "a@b.co"},
				{"HSETNX", "gitstack-subscriber-source", "a@b.co", "blog:the-rest-of-us"},
			},
		},
		"waitlist": {
			ip:   "198.51.100.15",
			body: `{"email":"a@b.co","list":"waitlist","source":"login","elapsed":5000}`,
			want: [][]string{
				{"SADD", "gitstack-waitlist", "a@b.co"},
				{"HSETNX", "gitstack-waitlist-source", "a@b.co", "login"},
			},
		},
		"no source": {
			ip:   "198.51.100.12",
			body: `{"email":"a@b.co","list":"subscribers","elapsed":5000}`,
			want: [][]string{{"SADD", "gitstack-subscribers", "a@b.co"}},
		},
		"malformed source": {
			ip:   "198.51.100.13",
			body: `{"email":"a@b.co","list":"subscribers","source":"<b>hi</b>","elapsed":5000}`,
			want: [][]string{{"SADD", "gitstack-subscribers", "a@b.co"}},
		},
		"source write fails": {
			ip:   "198.51.100.14",
			body: `{"email":"a@b.co","list":"waitlist","source":"login","elapsed":5000}`,
			fail: map[string]bool{"HSETNX": true},
			want: [][]string{
				{"SADD", "gitstack-waitlist", "a@b.co"},
				{"HSETNX", "gitstack-waitlist-source", "a@b.co", "login"},
			},
		},
		"no list": {
			ip:     "198.51.100.16",
			body:   `{"email":"a@b.co","source":"login"}`,
			status: http.StatusBadRequest,
		},
		"filled honeypot": {
			ip:   "198.51.100.18",
			body: `{"email":"a@b.co","list":"subscribers","website":"https://spam.example","elapsed":5000}`,
		},
		"sent too fast": {
			ip:   "198.51.100.19",
			body: `{"email":"a@b.co","list":"subscribers","elapsed":400}`,
		},
		"no elapsed": {
			ip:     "198.51.100.20",
			body:   `{"email":"a@b.co","list":"subscribers"}`,
			status: http.StatusBadRequest,
		},
		"unknown list": {
			ip:     "198.51.100.17",
			body:   `{"email":"a@b.co","list":"gs-waitlist"}`,
			status: http.StatusBadRequest,
		},
	} {
		t.Run(name, func(t *testing.T) {
			up := &fakeUpstash{fail: tc.fail}
			ts := httptest.NewServer(up)
			defer ts.Close()
			t.Setenv("UPSTASH_REDIS_REST_URL", ts.URL)
			t.Setenv("UPSTASH_REDIS_REST_TOKEN", "test")

			req := httptest.NewRequest(http.MethodPost, "/api/subscribe", strings.NewReader(tc.body))
			req.RemoteAddr = tc.ip + ":1234"
			rec := httptest.NewRecorder()
			(&Server{}).handleMarketingSubscribe(rec, req)
			want := tc.status
			if want == 0 {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body)
			}
			if got := listCmds(up.cmds); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("list commands = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestMarketingSubscribeRateLimitFakeSuccess pins the deliberate fake
// success: past the per-IP limit the handler answers 200 and writes
// nothing. The count is one Upstash key per client and hour, given an
// expiry when it is created.
func TestMarketingSubscribeRateLimitFakeSuccess(t *testing.T) {
	up := &fakeUpstash{}
	ts := httptest.NewServer(up)
	defer ts.Close()
	t.Setenv("UPSTASH_REDIS_REST_URL", ts.URL)
	t.Setenv("UPSTASH_REDIS_REST_TOKEN", "test")

	for i := range 6 {
		req := httptest.NewRequest(http.MethodPost, "/api/subscribe", strings.NewReader(`{"email":"a@b.co","list":"waitlist","source":"login","elapsed":5000}`))
		req.RemoteAddr = "198.51.100.2:1234"
		rec := httptest.NewRecorder()
		(&Server{}).handleMarketingSubscribe(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i+1, rec.Code)
		}
	}
	// Five signups write two list commands each; the sixth writes none.
	if got := len(listCmds(up.cmds)); got != 10 {
		t.Errorf("list commands = %d, want 10 (the sixth request is over the limit)", got)
	}
	var incrs, expires int
	for _, c := range up.cmds {
		switch c[0] {
		case "INCR":
			incrs++
			if !strings.HasPrefix(c[1], "gitstack-signup-rate:198.51.100.2:") {
				t.Errorf("rate key = %q, want the client's IP and hour", c[1])
			}
		case "EXPIRE":
			expires++
		}
	}
	if incrs != 6 || expires != 1 {
		t.Errorf("INCR %d times and EXPIRE %d, want 6 and 1", incrs, expires)
	}
}

// TestMarketingSubscribeRateLimitDown: when the count can't be read, the
// signup is still tried, so an Upstash outage shows as the signup's own
// error rather than a silent drop.
func TestMarketingSubscribeRateLimitDown(t *testing.T) {
	up := &fakeUpstash{fail: map[string]bool{"INCR": true}}
	ts := httptest.NewServer(up)
	defer ts.Close()
	t.Setenv("UPSTASH_REDIS_REST_URL", ts.URL)
	t.Setenv("UPSTASH_REDIS_REST_TOKEN", "test")

	req := httptest.NewRequest(http.MethodPost, "/api/subscribe", strings.NewReader(`{"email":"a@b.co","list":"subscribers","elapsed":5000}`))
	req.RemoteAddr = "198.51.100.3:1234"
	rec := httptest.NewRecorder()
	(&Server{}).handleMarketingSubscribe(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body)
	}
	if want := [][]string{{"SADD", "gitstack-subscribers", "a@b.co"}}; !reflect.DeepEqual(listCmds(up.cmds), want) {
		t.Errorf("list commands = %q, want %q", listCmds(up.cmds), want)
	}
}
