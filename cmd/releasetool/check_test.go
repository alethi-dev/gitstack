package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

func src(release string) Source {
	return Source{Release: release, MinClient: "0.9.0", MinServer: "0.9.0"}
}

func TestCheck(t *testing.T) {
	published := []string{"v0.9.3", "v0.10.0", "v0.10.1"}
	if err := Check("0.10.2", src("0.10.2"), published, nil); err != nil {
		t.Fatalf("Check(next patch) = %v; want nil", err)
	}
	if err := Check("0.11.0", src("0.11.0"), published, nil); err != nil {
		t.Fatalf("Check(next minor) = %v; want nil", err)
	}
	for _, c := range []struct{ version, source, want string }{
		{"v0.10.2", "0.10.2", "plain X.Y.Z"},
		{"0.10.2-rc.1", "0.10.2-rc.1", "plain X.Y.Z"},
		{"0.10.2", "0.10.1", `Release = "0.10.1"`},
		{"0.10.1", "0.10.1", "v0.10.1 is already published"},
		{"0.9.9", "0.9.9", "is not newer"},
	} {
		err := Check(c.version, src(c.source), published, nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Check(%q, %q) = %v; want an error containing %q", c.version, c.source, err, c.want)
		}
	}
}

// Each floor is at most X.(Y-1).0 (the previous major's last minor for
// X.0), plain, and never below the previous release's.
func TestCheckFloors(t *testing.T) {
	published := []string{"v0.9.3", "v0.10.1", "v0.11.4"}
	for _, c := range []struct {
		version              string
		minClient, minServer string
		prev                 *Floors
		want                 string // "" for no error
	}{
		{"0.12.0", "0.11.0", "0.11.0", nil, ""},
		{"0.12.3", "0.11.0", "0.10.0", nil, ""},
		{"0.12.0", "0.12.0", "0.11.0", nil, `MinClient = "0.12.0", above 0.11.0`},
		{"0.12.0", "0.11.0", "0.11.1", nil, `MinServer = "0.11.1", above 0.11.0`},
		{"0.12.0", "0.11", "0.11.0", nil, "not a plain X.Y.Z"},
		{"0.12.0", "0.11.0", "0.11.0-rc.1", nil, "not a plain X.Y.Z"},
		{"1.0.0", "0.11.0", "0.11.0", nil, ""},
		{"1.0.0", "0.12.0", "0.11.0", nil, `MinClient = "0.12.0", above 0.11.0`},
		{"0.12.0", "0.11.0", "0.11.0", &Floors{MinClient: "0.11.0", MinServer: "0.10.0"}, ""},
		{"0.12.0", "0.10.0", "0.11.0", &Floors{MinClient: "0.11.0", MinServer: "0.10.0"}, `MinClient = "0.10.0", below 0.11.0`},
		{"0.12.0", "0.11.0", "0.9.0", &Floors{MinClient: "0.11.0", MinServer: "0.10.0"}, `MinServer = "0.9.0", below 0.10.0`},
		{"0.12.0", "0.11.0", "0.11.0", &Floors{}, ""}, // a compat.json without floors
	} {
		s := Source{Release: c.version, MinClient: c.minClient, MinServer: c.minServer}
		err := Check(c.version, s, published, c.prev)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("Check(%s, %+v, prev %+v) = %v; want nil", c.version, s, c.prev, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("Check(%s, %+v, prev %+v) = %v; want an error containing %q", c.version, s, c.prev, err, c.want)
		}
	}
	if err := Check("2.0.0", Source{Release: "2.0.0", MinClient: "1.0.0", MinServer: "1.0.0"}, published, nil); err == nil ||
		!strings.Contains(err.Error(), "no 1.x release is published") {
		t.Errorf("Check(2.0.0 with no 1.x) = %v; want a refusal", err)
	}
}

// The floors this source carries pass the rules for its own Release
// line's next patch: a release review that only bumps Release goes through.
func TestSourceFloorsFitTheNextPatch(t *testing.T) {
	next := strings.Split(buildinfo.Release, ".")
	patch, _ := strconv.Atoi(next[2])
	version := next[0] + "." + next[1] + "." + strconv.Itoa(patch+1)
	s := source
	s.Release = version
	if err := Check(version, s, []string{"v" + buildinfo.Release}, nil); err != nil {
		t.Fatalf("Check(%s) with this source's floors = %v", version, err)
	}
}

// releasesServer serves n releases, newest first, 100 to a page, the
// newest one a draft. Releases from v0.11.0 on carry a compat.json whose
// floors are their previous minor.
func releasesServer(t *testing.T, n int) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		var minor int
		if _, err := fmt.Sscanf(r.URL.Path, "/assets/%d", &minor); err == nil {
			if r.Header.Get("Accept") != "application/octet-stream" {
				http.Error(w, "asset without octet-stream", http.StatusBadRequest)
				return
			}
			prev := fmt.Sprintf("0.%d.0", minor-1)
			_ = json.NewEncoder(w).Encode(Floors{MinClient: prev, MinServer: prev})
			return
		}
		if r.URL.Path != "/repos/o/r/releases" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		var page int
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		type rel struct {
			TagName string  `json:"tag_name"`
			Draft   bool    `json:"draft"`
			Assets  []Asset `json:"assets"`
		}
		var out []rel
		for i := (page - 1) * 100; i < page*100 && i < n; i++ {
			minor := n - i
			r := rel{TagName: fmt.Sprintf("v0.%d.0", minor), Draft: i == 0}
			if minor >= 11 {
				r.Assets = []Asset{{Name: compatAsset(r.TagName), URL: fmt.Sprintf("%s/assets/%d", srv.URL, minor)}}
			}
			out = append(out, r)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestReleasesPagesAndSkipsDrafts(t *testing.T) {
	srv := releasesServer(t, 150)
	g := &GitHub{API: srv.URL, Repo: "o/r", Token: "tok"}
	rels, err := g.Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 149 || rels[0].Tag != "v0.149.0" || rels[148].Tag != "v0.1.0" {
		t.Fatalf("Releases = %d, first %q, last %q; want 149 from v0.149.0 to v0.1.0", len(rels), rels[0].Tag, rels[len(rels)-1].Tag)
	}
	if last := newest(rels); last == nil || last.Tag != "v0.149.0" {
		t.Fatalf("newest = %+v; want v0.149.0", last)
	}
	f, err := g.Floors(context.Background(), rels[0])
	if err != nil || f == nil || f.MinClient != "0.148.0" || f.MinServer != "0.148.0" {
		t.Fatalf("Floors(v0.149.0) = %+v, %v; want 0.148.0 both", f, err)
	}
	if f, err := g.Floors(context.Background(), rels[148]); err != nil || f != nil {
		t.Fatalf("Floors(v0.1.0) = %+v, %v; want none", f, err)
	}
}

// run reads the newest release's floors and refuses a source whose floors
// went down from them.
func TestRunRefusesAFloorThatGoesDown(t *testing.T) {
	srv := releasesServer(t, 13) // newest published: v0.12.0, floors 0.11.0
	env := map[string]string{"GITHUB_API_URL": srv.URL, "GITHUB_TOKEN": "tok"}
	old := source
	t.Cleanup(func() { source = old })
	source = Source{Release: "0.13.0", MinClient: "0.12.0", MinServer: "0.10.0"}
	var out, errw bytes.Buffer
	code := run([]string{"check", "-repo", "o/r", "-version", "0.13.0"}, func(k string) string { return env[k] }, &out, &errw)
	if code != 1 || !strings.Contains(errw.String(), `MinServer = "0.10.0", below 0.11.0`) {
		t.Fatalf("run = %d, stderr %q; want a refusal naming MinServer", code, errw.String())
	}
	source.MinServer = "0.11.0"
	out.Reset()
	errw.Reset()
	if code := run([]string{"check", "-repo", "o/r", "-version", "0.13.0"}, func(k string) string { return env[k] }, &out, &errw); code != 0 {
		t.Fatalf("run = %d, stderr %q; want 0", code, errw.String())
	}
}

func TestRunRefusesAVersionTheSourceDoesNotName(t *testing.T) {
	srv := releasesServer(t, 3)
	env := map[string]string{"GITHUB_API_URL": srv.URL, "GITHUB_TOKEN": "tok"}
	var out, errw bytes.Buffer
	code := run([]string{"check", "-repo", "o/r", "-version", "99.0.0"}, func(k string) string { return env[k] }, &out, &errw)
	if code != 1 || !strings.Contains(errw.String(), buildinfo.Release) {
		t.Fatalf("run = %d, stderr %q; want 1 naming the source's Release %s", code, errw.String(), buildinfo.Release)
	}
}
