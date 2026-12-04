// Package tagop implements gs tag: making a tag with the user's own git
// and pushing that one ref, and deleting a tag on the server and locally.
//
// The server holds tags to its own rules (a tag push carries only tags, a
// tag never moves, it names a landed commit, only owners delete); this
// package turns its refusals into the fix to run, and keeps the clone in
// step with the server: a tag the server refused is not left behind.
package tagop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

// Remote is the remote gs tag pushes to, as gs push does.
const Remote = "origin"

// CreateOpts is one gs tag <name> [<rev>].
type CreateOpts struct {
	Workdir string
	Name    string
	// Rev is what to tag; "" is HEAD.
	Rev string
	// Message makes an annotated tag. Annotate without a message makes
	// one too, with the message from git's editor. Sign makes a signed
	// tag with the user's git signing setup.
	Message  string
	Annotate bool
	Sign     bool
	// Stdout and Stderr receive git's own output (an editor, a signing
	// prompt). Nil discards it.
	Stdout, Stderr io.Writer
	// Interactive is true when a person at a terminal can answer git's
	// editor. Without one, a tag that needs a message and has none is
	// refused before git runs, instead of git failing on an empty message.
	Interactive bool
}

// Tag is a tag gs made or deleted: its object (the tag object of an
// annotated tag) and the commit it names.
type Tag struct {
	Name      string `json:"name"`
	Object    string `json:"object"`
	Commit    string `json:"commit"`
	Annotated bool   `json:"annotated"`
	// Existing is true when the tag was already in the clone (made with
	// raw git tag, say) and gs pushed it as it was.
	Existing bool `json:"-"`
	// UpToDate is true when the server already had it.
	UpToDate bool `json:"-"`
}

// Create makes the tag locally (unless the clone already has it at the
// same commit) and pushes that one ref. A refused push deletes the tag
// Create made, so the clone and the server agree.
func Create(ctx context.Context, o CreateOpts) (*Tag, error) {
	if err := validName(ctx, o.Workdir, o.Name); err != nil {
		return nil, err
	}
	rev := o.Rev
	if rev == "" {
		rev = "HEAD"
	}
	commit, err := revParse(ctx, o.Workdir, rev+"^{commit}")
	if err != nil {
		return nil, &repostate.Recovery{Code: "unknown_rev", Msg: fmt.Sprintf("%s names no commit", rev)}
	}
	wantAnnotated := o.Message != "" || o.Annotate || o.Sign
	ref := "refs/tags/" + o.Name
	t := &Tag{Name: o.Name, Commit: commit}
	if obj, err := revParse(ctx, o.Workdir, ref); err == nil {
		have, _ := revParse(ctx, o.Workdir, ref+"^{commit}")
		if have != commit || wantAnnotated {
			return nil, &repostate.Recovery{
				Code: "tag_exists_locally",
				Msg:  fmt.Sprintf("tag %s already exists in this clone, at %s", o.Name, short(have)),
				Next: "gs tag -d " + o.Name + "   (removes it here, and on the server if it is there), then tag again",
			}
		}
		t.Object, t.Existing = obj, true
	} else {
		if o.Message == "" && !o.Interactive && (wantAnnotated || signsTags(ctx, o.Workdir)) {
			// git opens an editor for the message of an annotated or
			// signed tag (tag.gpgSign makes every tag signed); with no
			// terminal it fails with "no tag message?".
			return nil, &repostate.Recovery{
				Code: "tag_message_required",
				Msg:  fmt.Sprintf("tag %s needs a message: it is annotated or signed (git config tag.gpgSign), and there is no terminal for git's editor", o.Name),
				Next: fmt.Sprintf("gs tag %s %s -m \"<message>\"", o.Name, rev),
			}
		}
		args := []string{"tag"}
		switch {
		case o.Sign:
			args = append(args, "-s")
		case wantAnnotated:
			args = append(args, "-a")
		}
		if o.Message != "" {
			args = append(args, "-m", o.Message)
		}
		args = append(args, "--", o.Name, commit)
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", o.Workdir}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, orDiscard(o.Stdout), orDiscard(o.Stderr)
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("git tag %s: %w", o.Name, err)
		}
		if t.Object, err = revParse(ctx, o.Workdir, ref); err != nil {
			return nil, err
		}
	}
	t.Annotated = t.Object != commit

	out, err := push(ctx, o.Workdir, ref+":"+ref)
	if err != nil {
		if !t.Existing {
			// Leave no tag the server refused.
			_ = exec.CommandContext(ctx, "git", "-C", o.Workdir, "tag", "-d", "--", o.Name).Run()
		}
		return nil, refusal(ctx, o.Workdir, o.Name, out, err)
	}
	t.UpToDate = strings.Contains(out, "[up to date]") || strings.Contains(out, "Everything up-to-date")
	return t, nil
}

// signsTags reports whether the clone's git config signs every tag
// (tag.gpgSign), which makes a plain git tag a signed one that needs a
// message.
func signsTags(ctx context.Context, workdir string) bool {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "config", "--type=bool", "--get", "tag.gpgSign").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// Delete deletes the tag on the server, when it is there, then in the
// clone. Deleting on the server needs owner access on the repo.
func Delete(ctx context.Context, workdir, name string) (*Tag, error) {
	ref := "refs/tags/" + name
	remote, err := remoteObject(ctx, workdir, ref)
	if err != nil {
		return nil, err
	}
	local, _ := revParse(ctx, workdir, ref)
	if remote == "" && local == "" {
		return nil, &repostate.Recovery{Code: "tag_not_found", Msg: fmt.Sprintf("there is no tag %s here or on the server", name)}
	}
	t := &Tag{Name: name, Object: remote}
	if remote != "" {
		if out, err := push(ctx, workdir, ":"+ref); err != nil {
			return nil, refusal(ctx, workdir, name, out, err)
		}
	}
	if local != "" {
		if t.Object == "" {
			t.Object = local
		}
		if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "tag", "-d", "--", name).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git tag -d %s: %w: %s", name, err, strings.TrimSpace(string(out)))
		}
	}
	return t, nil
}

// push pushes one refspec to the remote, returning git's combined output.
func push(ctx context.Context, workdir, refspec string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "push", "--porcelain", Remote, refspec)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	err := cmd.Run()
	return buf.String(), err
}

// remoteObject is what the server has for ref, "" when it has none.
func remoteObject(ctx context.Context, workdir, ref string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "ls-remote", Remote, ref)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git ls-remote %s %s: %w: %s", Remote, ref, err, strings.TrimSpace(string(out)))
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == ref {
			return f[0], nil
		}
	}
	return "", nil
}

// refusalCode finds the server's tag refusal code in a push's output
// ("remote: error: tag_unlanded: ...").
var refusalCode = regexp.MustCompile(`error: (tag_[a-z_]+): `)

// codePrefix is a refusal code leading a server line, which the
// Recovery's code already carries.
var codePrefix = regexp.MustCompile(`^tag_[a-z_]+: `)

// refusal turns a refused tag push into its fix.
func refusal(ctx context.Context, workdir, name, out string, err error) error {
	lines := remoteLines(out)
	m := refusalCode.FindStringSubmatch(out)
	switch {
	case m != nil:
		r := &repostate.Recovery{Code: m[1], Msg: "the server refused tag " + name + ":\n" + lines}
		switch m[1] {
		case "tag_unlanded":
			r.Next = "land the review, then gs tag " + name + " " + Remote + "/" + lane.DefaultBranch(ctx, workdir, Remote) + "   (or name the landed commit)"
		case "tag_exists":
			r.Next = "a repo owner runs gs tag -d " + name + ", then tag again"
		case "tag_delete_owner":
			r.Next = "ask a repo owner to delete it"
		}
		return r
	case strings.Contains(out, "(already exists)"):
		// git refuses to replace a remote tag before the server is asked:
		// the clone's tag and the server's name different objects.
		return &repostate.Recovery{
			Code: "tag_exists",
			Msg:  "the server already has tag " + name + " at another object, and tags never move",
			Next: "a repo owner runs gs tag -d " + name + ", then tag again",
		}
	case strings.Contains(out, "refusing update to refs/tags/"):
		return &repostate.Recovery{Code: "tags_unsupported", Msg: "this server does not take tags yet; it needs an upgrade:\n" + lines}
	case strings.Contains(out, "lane_only") || strings.Contains(out, "do not have write access"):
		return &repostate.Recovery{Code: "lane_only", Msg: "only writers can push tags to this repo:\n" + lines}
	}
	if lines == "" {
		lines = strings.TrimSpace(out)
	}
	return fmt.Errorf("git push %s: %w\n%s", name, err, lines)
}

// remoteLines is the server's own lines of a push's output, without the
// "remote: " prefix.
func remoteLines(out string) string {
	var b []string
	for _, line := range strings.Split(out, "\n") {
		// git prefixes the hook's lines with "remote: ", and the hook's
		// own refusals start with one too; git pads them with spaces.
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "remote: "); ok && strings.TrimSpace(rest) != "" {
			rest = strings.TrimPrefix(strings.TrimSpace(rest), "remote: ")
			rest = strings.TrimPrefix(rest, "error: ")
			if m := codePrefix.FindString(rest); m != "" {
				rest = strings.TrimPrefix(rest, m)
			}
			b = append(b, "  "+rest)
		}
	}
	return strings.Join(b, "\n")
}

// validName refuses a tag name the server would: one git's check-ref-format
// refuses, or a dash-leading one.
func validName(ctx context.Context, workdir, name string) error {
	bad := func(why string) error {
		return &repostate.Recovery{Code: "tag_name", Msg: fmt.Sprintf("%q is not a tag name: %s", name, why)}
	}
	if name == "" {
		return bad("it is empty")
	}
	if strings.HasPrefix(name, "-") {
		return bad("tag names must not start with a dash")
	}
	if err := exec.CommandContext(ctx, "git", "-C", workdir, "check-ref-format", "refs/tags/"+name).Run(); err != nil {
		return bad("git does not allow it as a ref name")
	}
	return nil
}

func revParse(ctx context.Context, workdir, rev string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--verify", "--quiet", "--end-of-options", rev).Output()
	if err != nil {
		return "", errors.New("unknown revision " + rev)
	}
	return strings.TrimSpace(string(out)), nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}
