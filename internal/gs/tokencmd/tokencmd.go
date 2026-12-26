// Package tokencmd is gs token: make, list and revoke scoped tokens, the
// credentials for unattended jobs such as CI. A scoped token reaches one
// repo: it may read it and, with branch patterns, push the branches they
// match and open reviews on them. It acts as the user who made it, as an
// agent, and expires (docs/design/2026-12-24-scoped-tokens.md).
package tokencmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// CreateOptions is what gs token create asks for.
type CreateOptions struct {
	// Repo is "ns/name".
	Repo string
	// Push are the branch patterns (path.Match) the token may push; none
	// makes a token that may only read.
	Push []string
	// Expires is how long the token lives ("90d", "36h"); "" is the
	// server's default, 90 days.
	Expires string
	Name    string
}

// Created is gs token create --json: the token's record, its plaintext
// (Token, shown this once) and the server it belongs to, which a job sets
// as GS_SERVER.
type Created struct {
	reviewclient.ScopedToken
	Server string `json:"server"`
}

// Create makes a scoped token and prints it, the only time it is shown,
// with the two variables a job sets to use it. asJSON prints Created.
func Create(ctx context.Context, rc *reviewclient.Client, r *render.Renderer, o CreateOptions) error {
	if strings.TrimSpace(o.Name) == "" {
		return fmt.Errorf("name the token with --name, so its list and the audit log can tell it apart")
	}
	scopes := []string{"read"}
	if len(o.Push) > 0 {
		scopes = append(scopes, "push")
	}
	body := map[string]any{"repo": o.Repo, "scopes": scopes, "branches": o.Push, "name": o.Name, "expires_in": o.Expires}
	var tok reviewclient.ScopedToken
	if err := rc.Do(ctx, "POST", "/tokens", body, &tok); err != nil {
		return refusal(err)
	}
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(Created{ScopedToken: tok, Server: rc.Cfg.Server})
	}
	w := r.Out()
	reach := "read"
	if len(tok.Branches) > 0 {
		reach = "read, push " + strings.Join(tok.Branches, ", ")
	}
	fmt.Fprintf(w, "%s token %s %q for %s: %s; expires %s\n", r.OK("made"), r.ID(render.SafeLine(tok.ID)),
		render.SafeLine(tok.Name), render.SafeLine(tok.Repo), render.SafeLine(reach), render.SafeLine(day(tok.ExpiresAt)))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "This is the only time the token is shown. Store it as the secret GS_TOKEN where the job runs, with GS_SERVER beside it:")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  GS_TOKEN=%s\n", render.SafeLine(tok.Token))
	fmt.Fprintf(w, "  GS_SERVER=%s\n", render.SafeLine(rc.Cfg.Server))
	return nil
}

// tokenList is GET /api/v1/tokens.
type tokenList struct {
	Tokens []reviewclient.ScopedToken `json:"tokens"`
}

// List prints the caller's scoped tokens, oldest first, expired ones
// included. asJSON prints the server's {"tokens": [...]}.
func List(ctx context.Context, rc *reviewclient.Client, r *render.Renderer, now time.Time) error {
	var out tokenList
	if err := rc.Do(ctx, "GET", "/tokens", nil, &out); err != nil {
		return refusal(err)
	}
	if out.Tokens == nil {
		out.Tokens = []reviewclient.ScopedToken{}
	}
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(out)
	}
	if len(out.Tokens) == 0 {
		fmt.Fprintln(r.Out(), "no tokens; make one with gs token create --repo <ns>/<name> --push <branch> --name <name>")
		return nil
	}
	t := render.NewTable(r.Width())
	t.Flexible(1)
	t.Row(r.Dim("ID"), r.Dim("NAME"), r.Dim("REPO"), r.Dim("PUSH"), r.Dim("EXPIRES"), r.Dim("LAST USED"))
	for _, tok := range out.Tokens {
		push := r.Dim("read only")
		if len(tok.Branches) > 0 {
			push = render.SafeLine(strings.Join(tok.Branches, ", "))
		}
		expires := render.SafeLine(day(tok.ExpiresAt))
		if tok.Expired {
			expires = r.Bad("expired " + expires)
		}
		used := r.Dim("never")
		if ago := since(tok.LastUsedAt, now); ago != "" {
			used = ago
			if tok.LastUsedIP != "" {
				used += " from " + render.SafeLine(tok.LastUsedIP)
			}
		}
		repo := tok.Repo
		if repo == "" {
			repo = "repo " + tok.RepoID
		}
		t.Row(r.ID(render.SafeLine(tok.ID)), render.SafeLine(tok.Name), render.SafeLine(repo), push, expires, used)
	}
	for _, line := range t.Lines() {
		fmt.Fprintln(r.Out(), line)
	}
	return nil
}

// Revoked is gs token revoke --json.
type Revoked struct {
	Revoked string `json:"revoked"`
}

// Revoke deletes the scoped token id; it stops working at once.
func Revoke(ctx context.Context, rc *reviewclient.Client, w io.Writer, id string, asJSON bool) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("name the token to revoke: gs token revoke <id> (gs token list shows the ids)")
	}
	if err := rc.Do(ctx, "DELETE", "/tokens/"+url.PathEscape(id), nil, nil); err != nil {
		if reviewclient.IsErrorCode(err, "not_found") {
			return &notFoundError{id: id, err: err}
		}
		return refusal(err)
	}
	if asJSON {
		return json.NewEncoder(w).Encode(Revoked{Revoked: id})
	}
	fmt.Fprintf(w, "revoked token %s; it stops working now\n", render.SafeLine(id))
	return nil
}

// notFoundError is a revoke of a token the caller cannot see.
type notFoundError struct {
	id  string
	err error
}

func (e *notFoundError) Error() string {
	return "no token " + render.SafeLine(e.id) + " that you may revoke\n  next: gs token list"
}
func (e *notFoundError) Unwrap() error { return e.err }

// refusal words a refused token request as the server's message and code
// ("invalid branch pattern \"[\" (invalid_scope)"), keeping the code for
// --json. A scoped token's own refusals already read well.
func refusal(err error) error {
	var apiErr *reviewclient.APIError
	if errors.As(err, &apiErr) && apiErr.Message != "" && !clierr.IsTokenCode(apiErr.Code) {
		return &apiRefusal{apiErr}
	}
	return err
}

type apiRefusal struct{ *reviewclient.APIError }

func (e *apiRefusal) Error() string {
	return render.SafeLine(e.Message) + " (" + render.SafeLine(e.Code) + ")"
}
func (e *apiRefusal) Unwrap() error { return e.APIError }

// day is the date of an RFC 3339 stamp ("2027-03-25").
func day(stamp string) string {
	d, _, _ := strings.Cut(stamp, "T")
	return d
}

// since is how long ago stamp was, roughly ("3h ago"); "" when it is
// empty or unreadable.
func since(stamp string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Format("2006-01-02")
}
