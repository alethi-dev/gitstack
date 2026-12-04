package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// TestMinifiedServesOnlyCurrentArtifact pins the stale-artifact guard: the
// minified copy is served only when its recorded digest matches the source,
// so editing a script without rerunning the build serves the new source.
func TestMinifiedServesOnlyCurrentArtifact(t *testing.T) {
	src := "function hello() {\n  return 1;\n}\n"
	sum := sha256.Sum256([]byte(src))
	current := "/*src:" + hex.EncodeToString(sum[:])[:16] + "*/\nfunction hello(){return 1}\n"
	for _, tc := range []struct {
		name string
		fsys fstest.MapFS
		want string
	}{
		{"current", fstest.MapFS{"static/min/a.js": {Data: []byte(current)}}, "function hello(){return 1}\n"},
		{"stale", fstest.MapFS{"static/min/a.js": {Data: []byte("/*src:0000000000000000*/\nold()\n")}}, src},
		{"no header", fstest.MapFS{"static/min/a.js": {Data: []byte("old()")}}, src},
		{"not built", fstest.MapFS{}, src},
	} {
		if got := minifiedFrom(tc.fsys, "a.js", src); got != tc.want {
			t.Errorf("%s: minifiedFrom = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// stacks.js listens for events by name (EventSource has no wildcard), so
// its list must carry every name the web client's SSE bus knows
// (widgets/shared/sse.ts KNOWN_EVENTS, which the server's publish guard
// pins); a name missing here would never refresh the stacks page.
func TestStacksJSListensForEveryKnownEvent(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("widgets", "shared", "sse.ts"))
	if err != nil {
		t.Fatalf("read sse.ts: %v", err)
	}
	ts := string(b)
	start := strings.Index(ts, "const KNOWN_EVENTS = [")
	end := strings.Index(ts, "] as const")
	if start < 0 || end < start {
		t.Fatal("sse.ts: KNOWN_EVENTS array literal not found - update this test's markers")
	}
	names := regexp.MustCompile(`"([a-z_.]+)"`).FindAllStringSubmatch(ts[start:end], -1)
	if len(names) == 0 {
		t.Fatal("sse.ts: no event names parsed")
	}
	for _, m := range names {
		if m[1] == "hello" {
			continue // stacks.js handles hello itself
		}
		if !strings.Contains(StacksJS, `"`+m[1]+`"`) {
			t.Errorf("stacks.js EVENTS missing %q", m[1])
		}
	}
}
