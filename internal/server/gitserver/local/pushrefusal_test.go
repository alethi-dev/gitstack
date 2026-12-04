package local

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// The reporter adds its lines on band 2 just before a sidebanded stream's
// closing flush, however the stream is cut into writes, and leaves a
// stream without a sideband, or one that does not parse, as it was.
func TestRefusalReporter(t *testing.T) {
	lines := func() []string { return []string{"error: refused"} }
	pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	band1 := pkt("\x01" + pkt("unpack ok\n") + "0000")
	sidebanded := band1 + "0000"
	report := pkt("\x02error: refused\n")
	for _, tc := range []struct {
		name, in, want string
	}{
		{"sidebanded", sidebanded, band1 + report + "0000"},
		{"no sideband", "000eunpack ok\n0000", "000eunpack ok\n0000"},
		{"not pkt-lines", "zzzz garbage 0000", "zzzz garbage 0000"},
	} {
		for _, step := range []int{1, 3, 7, len(tc.in)} {
			var out bytes.Buffer
			r := newRefusalReporter(&out, lines)
			in := []byte(tc.in)
			for len(in) > 0 {
				k := min(step, len(in))
				if n, err := r.Write(in[:k]); err != nil || n != k {
					t.Fatalf("%s: Write = %d, %v; want %d", tc.name, n, err, k)
				}
				in = in[k:]
			}
			if out.String() != tc.want {
				t.Errorf("%s in writes of %d:\n got %q\nwant %q", tc.name, step, out.String(), tc.want)
			}
		}
	}
	var out bytes.Buffer
	r := newRefusalReporter(&out, func() []string { return nil })
	r.Write([]byte(sidebanded))
	if out.String() != sidebanded {
		t.Errorf("no refusal: got %q, want the stream unchanged", out.String())
	}
}

// writeAll feeds in to r in writes of step bytes.
func writeAll(t *testing.T, r *refusalReporter, in string, step int) {
	t.Helper()
	b := []byte(in)
	for len(b) > 0 {
		k := min(step, len(b))
		if n, err := r.Write(b[:k]); err != nil || n != k {
			t.Fatalf("Write = %d, %v; want %d", n, err, k)
		}
		b = b[k:]
	}
}

// When receive-pack died without its closing flush, finish adds the lines
// and the flush only when there is a refusal to tell; the sideband is
// read from the first packet git wrote (a progress or keepalive packet
// counts), or from the request when it wrote none.
func TestRefusalReporterFinish(t *testing.T) {
	pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	refused := func() []string { return []string{"error: refused"} }
	none := func() []string { return nil }
	report := pkt("\x02error: refused\n") + "0000"
	progress := pkt("\x02Resolving deltas\n")
	keepalive := pkt("\x01")
	for _, tc := range []struct {
		name    string
		written string
		asked   bool
		explain func() []string
		want    string
	}{
		{"nothing written, sideband asked", "", true, refused, report},
		{"nothing written, no sideband asked", "", false, refused, ""},
		{"nothing written, nothing to tell", "", true, none, ""},
		{"progress first", progress, false, refused, progress + report},
		{"a keepalive first", "0004" + keepalive, false, refused, "0004" + keepalive + report},
		{"died of something else", progress, true, none, progress},
		{"no sideband in the stream", pkt("unpack ok\n"), true, refused, pkt("unpack ok\n")},
		{"cut mid-packet", progress[:7], true, refused, progress[:7]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			r := newRefusalReporter(&out, tc.explain)
			r.asked = func() bool { return tc.asked }
			writeAll(t, r, tc.written, 3)
			if err := r.finish(); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.want {
				t.Fatalf("got %q, want %q", out.String(), tc.want)
			}
		})
	}
}

// capsReader reads the sideband from the first command's capabilities,
// however the request is cut into reads, and passes it through unchanged.
func TestCapsReader(t *testing.T) {
	pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	zero := strings.Repeat("0", 40)
	for _, tc := range []struct {
		caps string
		want bool
	}{
		{"report-status side-band-64k agent=git/2.39", true},
		{"report-status side-band", true},
		{"report-status", false},
	} {
		req := pkt(zero+" "+zero+" refs/heads/x\x00"+tc.caps+"\n") + "0000PACK..."
		c := &capsReader{r: iotest.OneByteReader(strings.NewReader(req))}
		got, err := io.ReadAll(c)
		if err != nil || string(got) != req {
			t.Fatalf("passed %q, %v; want the request unchanged", got, err)
		}
		if c.askedSideband() != tc.want {
			t.Errorf("caps %q: sideband %v, want %v", tc.caps, c.askedSideband(), tc.want)
		}
	}
}
