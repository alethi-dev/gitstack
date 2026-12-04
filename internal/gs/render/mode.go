// Package render centralizes gs CLI output: color, terminal width, output
// modes, and a width-aware column formatter. It is the only place that knows
// about ANSI color and truncation.
package render

import (
	"io"
	"os"

	"github.com/mattn/go-isatty"
	"golang.org/x/term"
)

// Options are the user-facing output flags, resolved once at startup.
type Options struct {
	Plain      bool // never color, no truncation, stable columns
	NoColor    bool // never color (NO_COLOR / --no-color)
	ForceColor bool // color even when the output is not a TTY (still yields to Plain/NoColor/JSON)
	JSON       bool // machine output
	Verbose    bool // expand collapsed detail
}

// Renderer holds the resolved output decision for one invocation.
type Renderer struct {
	out     io.Writer
	colored bool
	width   int // 0 == unlimited (no truncation)
	json    bool
	verbose bool
	tty     bool
}

// New resolves Options + env + TTY into a Renderer.
// Color precedence: JSON/Plain/NoColor/NO_COLOR force off; ForceColor forces on
// (when none of those disable it); otherwise auto-detect from the TTY.
func New(out io.Writer, opts Options) *Renderer {
	r := &Renderer{out: out, json: opts.JSON, verbose: opts.Verbose}

	f, isFile := out.(*os.File)
	isTTY := isFile && isatty.IsTerminal(f.Fd())
	r.tty = isTTY

	colored := isTTY || opts.ForceColor
	if opts.Plain || opts.NoColor || opts.JSON || os.Getenv("NO_COLOR") != "" {
		colored = false
	}
	r.colored = colored

	// Truncation width applies only when writing to a real terminal in a
	// human mode. Plain/JSON/non-TTY emit full, untruncated data.
	if isTTY && !opts.Plain && !opts.JSON {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			r.width = w
		} else {
			r.width = 80
		}
	}
	return r
}

func (r *Renderer) Out() io.Writer { return r.out }
func (r *Renderer) Width() int     { return r.width }
func (r *Renderer) JSON() bool     { return r.json }
func (r *Renderer) Verbose() bool  { return r.verbose }

// Terminal reports whether the output is a terminal. Output a script may
// feed to another program (a patch for git apply) is escaped (Safe) only
// there, so a pipe gets the bytes as they are.
func (r *Renderer) Terminal() bool { return r.tty }
