// Package vouch is the server's vouch gate (docs/design/2026-11-24-vouch.md):
// on a repo whose .gitstack/policy.toml has a [vouch] table, an account
// without write needs a vouch in the repo's trust list (VOUCHED.td) to file
// an issue or push a lane stack, and a denounced account is refused those
// and comments too.
//
// The trust list is read from the base branch and parsed once per blob
// (internal/vouch is the Trustdown format). An account is named in it two
// ways: github:<login> (and a bare <login>, which Vouch reads as GitHub's)
// through its linked GitHub identity, and <platform>:<handle>, where the
// platform is "gitstack" on gitstack.sh and the server's public host
// elsewhere.
package vouch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	trustdown "github.com/alethi-dev/gitstack/internal/vouch"
)

// Surface is what an account is trying to do.
type Surface string

const (
	// SurfaceIssues is filing an issue: refused for a denounced account,
	// and for an unvouched one when [vouch] require lists "issues".
	SurfaceIssues Surface = reviewpolicy.VouchIssues
	// SurfaceLanes is pushing or changing a stack in a lane: refused for a
	// denounced account, and for an unvouched one when require lists
	// "lanes".
	SurfaceLanes Surface = reviewpolicy.VouchLanes
	// SurfaceComments is a comment, a reply or an LGTM, on a review or an
	// issue: refused only for a denounced account, since asking is how an
	// unvouched one gets vouched.
	SurfaceComments Surface = "comments"
)

// Refusal codes.
const (
	CodeRequired    = "vouch_required"
	CodeDenounced   = "vouch_denounced"
	CodeUnavailable = "vouch_unavailable"
)

// MaxFileBytes is the largest trust list read; a bigger one is treated as
// unreadable, which closes the gate.
const MaxFileBytes = 1 << 20

// ErrTooLarge: the trust list is over MaxFileBytes.
var ErrTooLarge = fmt.Errorf("the trust list is over %d MiB", MaxFileBytes>>20)

// DefaultWritePath is where a repo with no trust list gets its first one.
const DefaultWritePath = reviewpolicy.VouchWritePath

// Refusal is why Check turned an account away.
type Refusal struct {
	// Code is CodeRequired, CodeDenounced or CodeUnavailable.
	Code string
	// Message is the refusal's first line, without the code.
	Message string
	// Hint is the second line: who can let them in and where to ask; ""
	// for none.
	Hint string
	// Entry is the line that would vouch for them (CodeRequired), File
	// the trust list it goes in, RequestURL where to ask ("" for
	// nowhere), and Source the list that denounced them (CodeDenounced).
	Entry      string
	File       string
	RequestURL string
	Source     string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Text() }

// Text is the message and hint as one line.
func (r *Refusal) Text() string {
	if r.Hint == "" {
		return r.Message
	}
	return r.Message + " " + r.Hint
}

// Remote renders the refusal as a push prints it: "remote: error: <code>:
// <message>", then the hint on a line of its own.
func (r *Refusal) Remote() string {
	out := "remote: error: " + r.Code + ": " + r.Message + "\n"
	if r.Hint != "" {
		out += "remote: " + r.Hint + "\n"
	}
	return out
}

// HTTPStatus is the status the API answers the refusal with.
func (r *Refusal) HTTPStatus() int {
	if r.Code == CodeUnavailable {
		return 503
	}
	return 403
}

// ConfigReader reads the landing policy (gitserver.Settings).
type ConfigReader interface {
	ReadConfig(ctx context.Context, repo gitserver.RepoID, rev string, paths []string) (gitserver.ConfigFiles, error)
}

// BlobReader reads the trust list (gitserver.Reads).
type BlobReader interface {
	ResolveRev(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.ResolvedRev, error)
	StatBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error)
	OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error)
}

// RepoGetter finds the repos denounce_from lists (registry.Store).
type RepoGetter interface {
	Get(ctx context.Context, ns, name string) (*registry.Repo, bool)
}

// Accounts finds the accounts a trust list's entries name.
type Accounts interface {
	// ByNames is every account whose GitHub login is one of logins or
	// whose handle is one of handles, compared lowercased.
	ByNames(ctx context.Context, logins, handles []string) ([]Account, error)
}

// Account is an account an entry names.
type Account struct {
	ULID        string
	Handle      string
	GitHubID    int64
	GitHubLogin string
	AvatarURL   string
}

// Config is what a Gate reads through.
type Config struct {
	Settings ConfigReader
	Reads    BlobReader
	// Repos finds denounce_from's repos; nil skips every one.
	Repos RepoGetter
	// Accounts finds the accounts entries name; nil treats every GitHub
	// login as held by one account.
	Accounts Accounts
	// PublicURL is the server's public origin: it names the server's
	// platform (Platform) and links a "#<n>" request.
	PublicURL string
}

// Gate answers who may file issues and push lanes on a repo.
type Gate struct {
	cfg      Config
	platform string
	// lists are parsed trust lists by blob id: a blob never changes, so
	// nothing needs invalidating.
	lists *lru.Cache[string, []trustdown.Line]
}

// listCacheSize bounds the parsed lists kept.
const listCacheSize = 512

// New is a Gate over cfg.
func New(cfg Config) *Gate {
	lists, err := lru.New[string, []trustdown.Line](listCacheSize)
	if err != nil {
		panic("vouch: cache: " + err.Error())
	}
	gitcaches.Register(lists.Purge)
	return &Gate{cfg: cfg, platform: Platform(cfg.PublicURL), lists: lists}
}

// Platform is the name this server's accounts go by in a trust list:
// "gitstack" on gitstack.sh, else the public URL's host without its port,
// so a list copied between servers never matches the wrong person.
func Platform(publicURL string) string {
	host := publicURL
	if u, err := url.Parse(publicURL); err == nil && u.Host != "" {
		host = u.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// A colon would split the handle (platform:name) in the wrong place,
	// so an IPv6 address spells its colons as dashes.
	host = strings.ReplaceAll(strings.ToLower(strings.Trim(host, "[]")), ":", "-")
	switch host {
	case "gitstack.sh", "www.gitstack.sh":
		return "gitstack"
	case "":
		return "localhost"
	}
	return host
}

// Platform is the name this server's accounts go by in a trust list.
func (g *Gate) Platform() string { return g.platform }

// Check reports whether u may act on surface in rec, nil when they may.
// Writers (authz.CanWrite: u must carry their org memberships) and the
// server's own actors always may, and so may everyone when the repo's
// policy has no [vouch] table. A trust list or policy that cannot be read
// refuses with CodeUnavailable: the gate fails closed. A nil Gate gates
// nothing.
func (g *Gate) Check(ctx context.Context, rec *registry.Repo, u *users.User, surface Surface) *Refusal {
	if g == nil || rec == nil || u == nil || refs.Synthetic(u.ULID) || authz.CanWrite(u, rec) {
		return nil
	}
	list, err := g.List(ctx, rec)
	if err != nil {
		return unavailable(rec)
	}
	if list == nil {
		return nil
	}
	st, err := list.Standing(ctx, g, u)
	if err != nil {
		return unavailable(rec)
	}
	repo := rec.QualifiedName()
	switch {
	case st.Status == trustdown.StatusDenounced:
		where := list.WritePath()
		if st.Source != "" {
			where = st.Source
		}
		return &Refusal{Code: CodeDenounced, Source: where,
			Message: "the maintainers of " + repo + " denounced you in " + where}
	case st.Status == trustdown.StatusVouched || surface == SurfaceComments || !list.Policy.Requires(string(surface)):
		return nil
	}
	what := "lane stacks"
	if surface == SurfaceIssues {
		what = "issues"
	}
	r := &Refusal{Code: CodeRequired, Entry: g.EntryFor(u), File: list.WritePath(), RequestURL: g.RequestURL(rec, list.Policy.Request),
		Message: repo + " takes " + what + " only from vouched contributors."}
	r.Hint = "A maintainer can add " + r.Entry + " to " + r.File + "."
	if r.RequestURL != "" {
		r.Hint += " Ask at " + r.RequestURL
	}
	return r
}

func unavailable(rec *registry.Repo) *Refusal {
	return &Refusal{Code: CodeUnavailable, Message: "the trust list of " + rec.QualifiedName() + " could not be read; retry in a moment"}
}

// EntryFor is the handle GitStack writes for u: github:<login> for an
// account with a linked GitHub identity, so the entry works for the
// project's Vouch actions on GitHub too, else <platform>:<handle>.
func (g *Gate) EntryFor(u *users.User) string {
	if u == nil {
		return ""
	}
	if u.GitHubID != 0 && u.GitHubLogin != "" {
		return trustdown.DefaultPlatform + ":" + strings.ToLower(u.GitHubLogin)
	}
	return g.platform + ":" + strings.ToLower(u.Handle)
}

// Names are the handles u goes by in a trust list: their GitHub login
// (when linked) and their handle on this server's platform.
func (g *Gate) Names(u *users.User) []trustdown.Handle {
	var out []trustdown.Handle
	if u.GitHubID != 0 && u.GitHubLogin != "" {
		out = append(out, trustdown.Handle{Platform: trustdown.DefaultPlatform, HasPlatform: true, Username: strings.ToLower(u.GitHubLogin)})
	}
	return append(out, trustdown.Handle{Platform: g.platform, HasPlatform: true, Username: strings.ToLower(u.Handle)})
}

// RequestURL links [vouch] request: an issue reference ("I12", "#12") is
// that issue's page on the repo, an https URL itself; "" for none.
func (g *Gate) RequestURL(rec *registry.Repo, request string) string {
	if request == "" || strings.Contains(request, "://") {
		return request
	}
	// An issue reference: its page, which reads the reference with the
	// repo's prefix map ("#12" is GitHub's 12, "I12" GitStack's).
	return strings.TrimRight(g.cfg.PublicURL, "/") + "/" + rec.Namespace + "/" + rec.Name + "/issues/" + url.PathEscape(strings.TrimPrefix(request, "#"))
}

// List is a repo's trust list as the gate reads it.
type List struct {
	// Enabled: the policy has a [vouch] table, so the gate is on.
	Enabled bool
	// Policy is the [vouch] table in force; Invalid, why it could not be
	// used (Policy is then the closed gate).
	Policy  reviewpolicy.Vouch
	Invalid error
	// Commit is the base branch commit everything was read at.
	Commit string
	// Path is the trust list's path, "" when the branch has none; Blob is
	// its blob id.
	Path string
	Blob string
	// Lines are the list's lines, comments and blanks included.
	Lines []trustdown.Line
	// Imports are denounce_from's repos, in order.
	Imports []Import
}

// Import is one denounce_from repo's list: only its denounces.
type Import struct {
	Repo string
	// Path is the list read there; Denounces its denounce entries.
	Path      string
	Denounces []trustdown.Line
	// Skipped says why the repo's list is not applied ("" when it is).
	Skipped string
}

// WritePath is where an entry for the list goes: the list in force, else
// the file [vouch] names, else DefaultWritePath.
func (l *List) WritePath() string {
	switch {
	case l.Path != "":
		return l.Path
	case l.Policy.File != "":
		return l.Policy.File
	}
	return DefaultWritePath
}

// List reads rec's trust list from its base branch: nil when the policy
// has no [vouch] table (nothing is gated) or the branch has no commits.
// An error means the policy or the list could not be read.
func (g *Gate) List(ctx context.Context, rec *registry.Repo) (*List, error) {
	return g.read(ctx, rec, false)
}

// ReadList is List for a page or a command that shows the list: it reads
// one whether or not the policy has a [vouch] table (Enabled says), from
// the default places when it has none. Nil only for an unborn branch.
func (g *Gate) ReadList(ctx context.Context, rec *registry.Repo) (*List, error) {
	return g.read(ctx, rec, true)
}

// ListAt reads rec's trust list as it stands at commit (a vouch review's
// tip), where that commit's policy says it is, as ReadList does. Its
// denounce_from lists are not read.
func (g *Gate) ListAt(ctx context.Context, rec *registry.Repo, commit string) (*List, error) {
	return g.readAt(ctx, rec, commit, true, false)
}

func (g *Gate) read(ctx context.Context, rec *registry.Repo, always bool) (*List, error) {
	commit, err := g.resolve(ctx, rec)
	if err != nil || commit == "" {
		return nil, err
	}
	return g.readAt(ctx, rec, commit, always, true)
}

func (g *Gate) readAt(ctx context.Context, rec *registry.Repo, commit string, always, imports bool) (*List, error) {
	files, err := g.cfg.Settings.ReadConfig(ctx, rec.RepoID(), commit, []string{reviewpolicy.PolicyPath})
	if err != nil {
		return nil, fmt.Errorf("vouch: read policy: %w", err)
	}
	f := reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], nil, rec)
	if !f.HasVouch && !always {
		return nil, nil
	}
	l := &List{Enabled: f.HasVouch, Policy: f.Vouch, Invalid: f.VouchInvalid, Commit: commit}
	if l.Path, l.Blob, l.Lines, err = g.readList(ctx, rec, commit, f.Vouch.Paths()); err != nil {
		return nil, err
	}
	if !imports {
		return l, nil
	}
	for _, name := range f.Vouch.DenounceFrom {
		if name == rec.QualifiedName() {
			continue
		}
		l.Imports = append(l.Imports, g.importList(ctx, name))
	}
	return l, nil
}

// resolve is rec's base branch tip, "" for an unborn branch.
func (g *Gate) resolve(ctx context.Context, rec *registry.Repo) (string, error) {
	rev, err := g.cfg.Reads.ResolveRev(ctx, rec.RepoID(), "refs/heads/"+rec.BaseBranch())
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("vouch: resolve %s: %w", rec.BaseBranch(), err)
	}
	return rev.SHA, nil
}

// readList reads the first of paths that exists at commit; none is an
// empty list.
func (g *Gate) readList(ctx context.Context, rec *registry.Repo, commit string, paths []string) (path, blob string, lines []trustdown.Line, err error) {
	for _, p := range paths {
		req := gitserver.BlobRequest{Repo: rec.RepoID(), Commit: commit, Path: p, MaxBytes: MaxFileBytes}
		info, err := g.cfg.Reads.StatBlob(ctx, req)
		if errors.Is(err, gitserver.ErrPathNotFound) || errors.Is(err, gitserver.ErrNotABlob) {
			continue
		}
		if err != nil {
			return "", "", nil, fmt.Errorf("vouch: stat %s: %w", p, err)
		}
		if info.Size > MaxFileBytes {
			return p, info.BlobSHA, nil, fmt.Errorf("vouch: %s: %w", p, ErrTooLarge)
		}
		if cached, ok := g.lists.Get(info.BlobSHA); ok {
			return p, info.BlobSHA, cached, nil
		}
		_, rc, err := g.cfg.Reads.OpenBlob(ctx, req)
		if errors.Is(err, gitserver.ErrBlobTooLarge) {
			return p, info.BlobSHA, nil, fmt.Errorf("vouch: %s: %w", p, ErrTooLarge)
		}
		if err != nil {
			return "", "", nil, fmt.Errorf("vouch: read %s: %w", p, err)
		}
		var buf bytes.Buffer
		_, err = io.Copy(&buf, io.LimitReader(rc, MaxFileBytes+1))
		rc.Close()
		if err != nil {
			return "", "", nil, fmt.Errorf("vouch: read %s: %w", p, err)
		}
		if buf.Len() > MaxFileBytes {
			return p, info.BlobSHA, nil, fmt.Errorf("vouch: %s: %w", p, ErrTooLarge)
		}
		parsed := trustdown.Parse(buf.Bytes())
		g.lists.Add(info.BlobSHA, parsed)
		return p, info.BlobSHA, parsed, nil
	}
	return "", "", nil, nil
}

// importList reads a denounce_from repo's list: its own [vouch] file,
// else the default places, at its base branch tip. Only public repos on
// this server are read, so one repo never reveals another private repo's
// list; anything that keeps it from being read skips it.
func (g *Gate) importList(ctx context.Context, name string) Import {
	imp := Import{Repo: name}
	ns, repoName, _ := strings.Cut(name, "/")
	var rec *registry.Repo
	if g.cfg.Repos != nil {
		rec, _ = g.cfg.Repos.Get(ctx, ns, repoName)
	}
	if rec == nil || rec.Visibility != registry.VisibilityPublic {
		// A private repo reads as missing: its existence is not ours to say.
		imp.Skipped = "no public repository by that name on this server"
		return imp
	}
	commit, err := g.resolve(ctx, rec)
	if err != nil {
		imp.Skipped = "could not be read"
		return imp
	}
	if commit == "" {
		imp.Skipped = "has no trust list"
		return imp
	}
	paths := reviewpolicy.VouchDefaultPaths
	if files, err := g.cfg.Settings.ReadConfig(ctx, rec.RepoID(), commit, []string{reviewpolicy.PolicyPath}); err != nil {
		imp.Skipped = "could not be read"
		return imp
	} else if f := reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], nil, rec); f.HasVouch && f.VouchInvalid == nil {
		paths = f.Vouch.Paths()
	}
	path, _, lines, err := g.readList(ctx, rec, commit, paths)
	switch {
	case errors.Is(err, ErrTooLarge):
		imp.Skipped = "its trust list is over 1 MiB"
		return imp
	case err != nil:
		imp.Skipped = "could not be read"
		return imp
	case path == "":
		imp.Skipped = "has no trust list"
		return imp
	}
	imp.Path = path
	for _, l := range lines {
		if l.Kind == trustdown.Denounced {
			imp.Denounces = append(imp.Denounces, l)
		}
	}
	return imp
}

// Standing is an account's status in a list.
type Standing struct {
	Status trustdown.Status
	// Entry is the line that decided it; Source, the denounce_from repo
	// it came from ("" for the repo's own list).
	Entry  trustdown.Line
	Source string
}

// Standing is u's status in l: checked under each of their names, any
// denounce (the repo's own or an imported one) wins, then any vouch, else
// unknown. Within one name the first entry in file order decides, as in
// Vouch. A GitHub login two accounts hold (one stale after a GitHub
// rename) vouches for neither and denounces both.
func (l *List) Standing(ctx context.Context, g *Gate, u *users.User) (Standing, error) {
	names := g.Names(u)
	var vouched *Standing
	for _, h := range names {
		e, ok := trustdown.Find(l.Lines, h, trustdown.DefaultPlatform)
		if !ok {
			continue
		}
		if e.Kind == trustdown.Denounced {
			return Standing{Status: trustdown.StatusDenounced, Entry: e}, nil
		}
		if vouched == nil {
			if h.Platform == trustdown.DefaultPlatform {
				shared, err := g.loginShared(ctx, h.Username)
				if err != nil {
					return Standing{}, err
				}
				if shared {
					continue
				}
			}
			vouched = &Standing{Status: trustdown.StatusVouched, Entry: e}
		}
	}
	for _, imp := range l.Imports {
		for _, h := range names {
			if e, ok := trustdown.Find(imp.Denounces, h, trustdown.DefaultPlatform); ok {
				return Standing{Status: trustdown.StatusDenounced, Entry: e, Source: imp.Repo}, nil
			}
		}
	}
	if vouched != nil {
		return *vouched, nil
	}
	return Standing{Status: trustdown.StatusUnknown}, nil
}

// loginShared reports whether more than one account holds the GitHub
// login.
func (g *Gate) loginShared(ctx context.Context, login string) (bool, error) {
	if g.cfg.Accounts == nil {
		return false, nil
	}
	accounts, err := g.cfg.Accounts.ByNames(ctx, []string{login}, nil)
	if err != nil {
		return false, fmt.Errorf("vouch: accounts for github:%s: %w", login, err)
	}
	n := 0
	for _, a := range accounts {
		if strings.EqualFold(a.GitHubLogin, login) {
			n++
		}
	}
	return n > 1, nil
}

// Status is u's standing in rec's trust list for a page that shows it: ok
// is false when the repo has no [vouch] table. Writers are not special
// here; the caller decides whom to show.
func (g *Gate) Status(ctx context.Context, rec *registry.Repo, u *users.User) (st Standing, ok bool, err error) {
	if g == nil || rec == nil || u == nil {
		return Standing{}, false, nil
	}
	list, err := g.List(ctx, rec)
	if err != nil || list == nil {
		return Standing{}, false, err
	}
	st, err = list.Standing(ctx, g, u)
	return st, err == nil, err
}
