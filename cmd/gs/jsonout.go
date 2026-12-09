package main

import (
	"encoding/json"
	"io"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// jsonDoc is the one JSON document a write command prints under --json.
type jsonDoc struct {
	out     io.Writer
	restore func()
}

// startJSON begins --json output for a write command, or returns nil when
// --json is off. Write commands print human progress from many layers
// (fmt.Print, renderers over os.Stdout, git subprocesses), so rather than
// thread a writer through each, os.Stdout points at stderr until done is
// called: that text stays visible on stderr, and stdout carries only the
// document emit writes. Call done (deferred) before returning.
func startJSON(c *cli.Command) *jsonDoc {
	if !renderOptions(c).JSON {
		return nil
	}
	real := os.Stdout
	os.Stdout = os.Stderr
	return &jsonDoc{out: real, restore: func() { os.Stdout = real }}
}

// done restores os.Stdout. Safe on a nil doc.
func (d *jsonDoc) done() {
	if d != nil {
		d.restore()
	}
}

// emit writes v as one line of JSON to the real stdout.
func (d *jsonDoc) emit(v any) error {
	return json.NewEncoder(d.out).Encode(v)
}

// emitJSON writes v as the command's --json document; a no-op without
// --json.
func emitJSON(doc *jsonDoc, v any) error {
	if doc == nil {
		return nil
	}
	return doc.emit(v)
}

// pushJSON is the --json shape of a push: `gs push`, and the push field of
// a create or commit that pushed.
type pushJSON struct {
	Branch    string         `json:"branch"`
	UpToDate  bool           `json:"up_to_date"`
	Patchsets []patchsetJSON `json:"patchsets"`
}

type patchsetJSON struct {
	ReviewID string `json:"review_id"`
	Num      int    `json:"num"`
	// Kind is initial, extended, revised or rebased (render.PatchsetKind).
	Kind string `json:"kind"`
}

func pushResultJSON(res *push.Result) *pushJSON {
	if res == nil {
		return nil
	}
	out := &pushJSON{Branch: res.Branch, UpToDate: pushIsNoop(res), Patchsets: []patchsetJSON{}}
	for _, p := range res.Patchsets {
		out.Patchsets = append(out.Patchsets, patchsetJSON{ReviewID: p.ReviewID, Num: p.Num, Kind: render.PatchsetKind(p.Kind)})
	}
	return out
}

// createdReviewJSON names a review gs created: `gs review create --json`,
// and the create fields of `gs commit --review --json`.
type createdReviewJSON struct {
	ReviewID string `json:"review_id"`
	URL      string `json:"url"`
	Position int    `json:"position"`
	// Description says what --description did: set, kept (the stack
	// already had one), or failed. Omitted without --description.
	Description string `json:"description,omitempty"`
	// Push is the push that followed the carve. Omitted when nothing was
	// pushed, with PushDeferred saying the stack still needs one.
	Push         *pushJSON `json:"push,omitempty"`
	PushDeferred bool      `json:"push_deferred,omitempty"`
}

// commitJSON is `gs commit --json` and `gs amend --json`. ReviewID is the
// review the commit joined; with --review the create fields follow, and
// review_id is the new review.
type commitJSON struct {
	SHA      string   `json:"sha"`
	ReviewID string   `json:"review_id,omitempty"`
	Rebased  []string `json:"rebased,omitempty"`
	// Emptied names the reviews the edit left changing nothing.
	Emptied []string `json:"emptied,omitempty"`
	*createdReviewJSON
}
