package local

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// A commit-step refusal on a push's sideband (docs/design/2026-10-17-
// cloud-storage.md, "A push", left for the flip). When the commit step
// refuses one of receive-pack's ref transactions, git reports the ref to
// the client only as "failed to update ref": the reference-transaction
// hook's stderr goes to the server's, not the client's. So the push's
// output passes through refusalReporter, which, just before receive-pack's
// closing flush, asks the push's write why the commit step refused
// (gitcmd.HookRefusal, through explain) and puts the reason on sideband
// band 2, which the client prints as "remote: ..." lines beside git's own
// report.
//
// On git 2.39 a refused prepared transaction kills receive-pack ("ref
// updates aborted by hook") before it reports or flushes, so the lines
// are also written when receive-pack has exited without its closing
// flush (finish), followed by that flush, which the client's http helper
// waits for: the client prints the lines, then reports the push failed.
//
// Only a push that negotiated a sideband (every git client asks for
// side-band-64k) gets the lines: without one, the report-status
// pkt-lines are the stream itself, and a line added there would break it.
// Whether it did is read from the first packet receive-pack writes, or,
// when it wrote none, from the capabilities on the push's first command
// (capsReader). Output that does not parse as pkt-lines is passed through
// untouched.

// refusalReporter passes receive-pack's output to w as it comes, and
// writes explain's lines on band 2 before the first flush-pkt, when the
// stream is sidebanded and explain has any.
type refusalReporter struct {
	w       io.Writer
	explain func() []string

	head        [4]byte
	headN       int
	left        int  // payload bytes left in the current packet
	first       bool // the next payload byte is a packet's first
	seenData    bool // a data packet's band was looked at
	sideband    bool
	reported    bool
	passThrough bool // the stream stopped parsing as pkt-lines
	// asked reports whether the push's request asked for a sideband, for
	// a stream receive-pack wrote no packet of; nil is no.
	asked func() bool
}

func newRefusalReporter(w io.Writer, explain func() []string) *refusalReporter {
	return &refusalReporter{w: w, explain: explain}
}

// finish writes explain's lines when receive-pack exited without its
// closing flush, at a packet boundary of a sidebanded stream. With no
// refusal to tell, it writes nothing: receive-pack died of something
// else (the pack cap, the timeout, index-pack), and the stream stays as
// git left it, which the client reports as the remote end hanging up,
// not as a push that ended cleanly with no report.
func (r *refusalReporter) finish() error {
	if r.reported || r.passThrough || r.headN != 0 || r.left != 0 {
		return nil
	}
	sideband := r.sideband
	if !r.seenData {
		sideband = r.asked != nil && r.asked()
	}
	if !sideband {
		return nil
	}
	r.reported = true
	lines := r.explain()
	if len(lines) == 0 {
		return nil
	}
	if err := r.report(lines); err != nil {
		return err
	}
	// The closing flush receive-pack never wrote: without it the client's
	// http helper waits for more of the response and the push hangs.
	_, err := io.WriteString(r.w, "0000")
	return err
}

// capsReader passes a push's request through and notes whether its first
// pkt-line, the first command with its capabilities after a NUL, asks for
// a sideband.
type capsReader struct {
	r        io.Reader
	buf      []byte
	done     bool
	sideband bool
}

func (c *capsReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if !c.done && n > 0 {
		c.buf = append(c.buf, p[:n]...)
		c.scan()
	}
	return n, err
}

func (c *capsReader) scan() {
	if len(c.buf) < 4 {
		return
	}
	size, err := strconv.ParseUint(string(c.buf[:4]), 16, 16)
	if err != nil || size < 4 {
		c.done, c.buf = true, nil
		return
	}
	if len(c.buf) < int(size) {
		return
	}
	line := string(c.buf[4:size])
	if _, caps, ok := strings.Cut(line, "\x00"); ok {
		c.sideband = strings.Contains(caps, "side-band")
	}
	c.done, c.buf = true, nil
}

// askedSideband is whether the request asked for a sideband, once its
// first command was read.
func (c *capsReader) askedSideband() bool { return c.sideband }

func (r *refusalReporter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		if r.passThrough {
			m, err := r.w.Write(p)
			return n + m, err
		}
		if r.left > 0 {
			if r.first && !r.seenData {
				r.seenData = true
				r.sideband = p[0] >= 1 && p[0] <= 3
			}
			r.first = false
			k := min(r.left, len(p))
			m, err := r.w.Write(p[:k])
			n += m
			if err != nil {
				return n, err
			}
			r.left -= k
			p = p[k:]
			continue
		}
		k := min(4-r.headN, len(p))
		copy(r.head[r.headN:], p[:k])
		r.headN += k
		p = p[k:]
		n += k
		if r.headN < 4 {
			continue
		}
		r.headN = 0
		size, err := strconv.ParseUint(string(r.head[:]), 16, 16)
		// 0001 and 0002 are protocol v2's delim and response-end packets,
		// and 0004 an empty one; 0003 is no packet at all.
		if err != nil || size == 3 {
			r.passThrough = true
			if _, err := r.w.Write(r.head[:]); err != nil {
				return n, err
			}
			continue
		}
		if size == 0 && r.sideband && !r.reported {
			r.reported = true
			if err := r.report(r.explain()); err != nil {
				return n, err
			}
		}
		if _, err := r.w.Write(r.head[:]); err != nil {
			return n, err
		}
		if size > 4 {
			r.left, r.first = int(size)-4, true
		}
	}
	return n, nil
}

// report writes lines as band-2 packets.
func (r *refusalReporter) report(lines []string) error {
	for _, line := range lines {
		line = strings.TrimRight(line, "\n") + "\n"
		if len(line) > 65515-1 {
			line = line[:65514-1] + "\n"
		}
		if _, err := fmt.Fprintf(r.w, "%04x\x02%s", len(line)+5, line); err != nil {
			return err
		}
	}
	return nil
}

// refusalLines is what a push's client is told of the commit step's
// refusal err, nil for none.
func refusalLines(err error) []string {
	if err == nil {
		return nil
	}
	var ref *repocache.Refusal
	reason := err.Error()
	if errors.As(err, &ref) {
		reason = string(ref.Reason)
	}
	stored := "the refused update was not stored; push again in a moment"
	switch {
	case ref != nil && ref.Reason == repocache.ReasonUnknown:
		stored = "whether the refused update was stored is unknown; fetch to see, then push again if it was not"
	case errors.Is(err, repocache.ErrRetry):
		stored = "the refused update was not stored; fetch (gs sync) and push again"
	}
	return []string{
		"error: the server's storage refused the ref update: " + reason,
		"error: " + err.Error(),
		"error: " + stored,
	}
}
