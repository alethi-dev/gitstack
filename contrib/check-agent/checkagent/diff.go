package checkagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
)

// change is the diff a check reviews, cut to what the model is sent.
type change struct {
	From, To string
	// Files are every path the change touches; Shown how many of them
	// Patch covers in full.
	Files []string
	Shown int
	// Patch is the unified diff of the first Shown files.
	Patch string
	// CutBytes: a file was left out, or cut, to keep Patch under the byte
	// cap; CutFiles: files were left out over the file cap.
	CutBytes, CutFiles bool
	// PromptAt is the commit the checks' prompts are read from: where the
	// change starts, never the change itself.
	PromptAt string
}

// notes are the summary's words for what the model was not sent, "" when
// it saw the whole change.
func (c change) notes() string {
	if c.Shown >= len(c.Files) && !c.CutBytes {
		return ""
	}
	return fmt.Sprintf("Reviewed %d of %d files; the diff was too large to send whole.", c.Shown, len(c.Files))
}

// omitted are the paths Patch leaves out.
func (c change) omitted() []string {
	if c.Shown >= len(c.Files) {
		return nil
	}
	return c.Files[c.Shown:]
}

// diff is the change from..to, with at most maxFiles files and maxBytes
// bytes of patch. Renames show as a delete and an add, so each file's
// section names one path.
func (r *repo) diff(ctx context.Context, from, to string, maxFiles, maxBytes int) (change, error) {
	c := change{From: from, To: to}
	stat, err := r.git(ctx, 8<<20, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", from, to, "--")
	if err != nil && !errors.Is(err, errTooLarge) {
		return c, err
	}
	for _, rec := range strings.Split(string(stat), "\x00") {
		if parts := strings.SplitN(rec, "\t", 3); len(parts) == 3 && parts[2] != "" {
			c.Files = append(c.Files, parts[2])
		}
	}
	if len(c.Files) == 0 {
		return c, nil
	}
	raw, err := r.git(ctx, int64(maxBytes), "diff", "--no-color", "--no-renames", "--no-ext-diff", "--no-textconv", "-U3", from, to, "--")
	if err != nil && !errors.Is(err, errTooLarge) {
		return c, err
	}
	truncated := errors.Is(err, errTooLarge)
	sections := splitSections(raw)
	var patch bytes.Buffer
	for i, s := range sections {
		last := i == len(sections)-1
		switch {
		case c.Shown == maxFiles:
			c.CutFiles = true
		case last && truncated && c.Shown > 0:
			// The cap cut this file short: leave it out whole.
			c.CutBytes = true
		case last && truncated:
			// The first file alone is over the cap: send what fits.
			patch.Write(s)
			patch.WriteString("\n[the rest of this file's diff was cut]\n")
			c.Shown++
			c.CutBytes = true
		default:
			patch.Write(s)
			c.Shown++
			continue
		}
		break
	}
	if c.Shown < len(c.Files) && !c.CutFiles && !c.CutBytes {
		c.CutBytes = true
	}
	c.Patch = patch.String()
	return c, nil
}

// splitSections cuts a unified diff into one piece per file, each
// starting at its "diff --git" line.
func splitSections(raw []byte) [][]byte {
	const head = "diff --git "
	var out [][]byte
	start := -1
	for i := 0; i < len(raw); {
		if bytes.HasPrefix(raw[i:], []byte(head)) && (i == 0 || raw[i-1] == '\n') {
			if start >= 0 {
				out = append(out, raw[start:i])
			}
			start = i
		}
		j := bytes.IndexByte(raw[i:], '\n')
		if j < 0 {
			break
		}
		i += j + 1
	}
	if start >= 0 {
		out = append(out, raw[start:])
	}
	return out
}
