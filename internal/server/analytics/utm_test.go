package analytics

import (
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestUTMParams(t *testing.T) {
	q := url.Values{
		"utm_source":   {"bsky"},
		"utm_campaign": {"ai-volume"},
		"utm_medium":   {""},
		"ref":          {"hn"},
	}
	want := map[string]string{"utm_source": "bsky", "utm_campaign": "ai-volume"}
	if got := UTMParams(q); !reflect.DeepEqual(got, want) {
		t.Errorf("UTMParams = %v, want %v", got, want)
	}
	if got := UTMParams(url.Values{"ref": {"hn"}}); got != nil {
		t.Errorf("UTMParams without utm_* = %v, want nil", got)
	}
}

// A value is capped so a hand-built link cannot park an arbitrarily large
// string in the sign-in state the server keeps for ten minutes.
func TestUTMParamsCapsValueLength(t *testing.T) {
	got := UTMParams(url.Values{"utm_campaign": {strings.Repeat("x", 500)}})
	if n := len(got["utm_campaign"]); n != maxUTMValueLen {
		t.Errorf("capped length = %d, want %d", n, maxUTMValueLen)
	}
}

func TestLandingUTM(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		referer string
		want    map[string]string
	}{
		{
			name:    "own query wins",
			target:  "/login?utm_campaign=own",
			referer: "http://example.com/blog/post?utm_campaign=ref",
			want:    map[string]string{"utm_campaign": "own"},
		},
		{
			name:    "same-host referer",
			target:  "/login",
			referer: "http://example.com/blog/post?utm_source=bsky&utm_campaign=ai-volume",
			want:    map[string]string{"utm_source": "bsky", "utm_campaign": "ai-volume"},
		},
		{
			name:    "other-host referer is someone else's campaign",
			target:  "/login",
			referer: "https://elsewhere.dev/?utm_campaign=theirs",
			want:    nil,
		},
		{
			name:   "nothing",
			target: "/login",
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://example.com"+tc.target, nil)
			if tc.referer != "" {
				r.Header.Set("Referer", tc.referer)
			}
			if got := LandingUTM(r); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("LandingUTM = %v, want %v", got, tc.want)
			}
		})
	}
}

// UTMQuery keeps only the utm_* keys and encodes them in key order, so a
// tagged page always names the same share URL.
func TestUTMQuery(t *testing.T) {
	q := url.Values{
		"utm_source":   {"linkedin"},
		"utm_medium":   {"social"},
		"utm_campaign": {"launch week"},
		"ref":          {"hn"},
		"tour":         {"home"},
	}
	if got, want := UTMQuery(q), "utm_campaign=launch+week&utm_medium=social&utm_source=linkedin"; got != want {
		t.Errorf("UTMQuery = %q, want %q", got, want)
	}
	if got := UTMQuery(url.Values{"ref": {"hn"}}); got != "" {
		t.Errorf("UTMQuery without utm_* = %q, want empty", got)
	}
}
