package users

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/log"
)

// githubNoreplyDomain is GitHub's private commit email domain.
const githubNoreplyDomain = "users.noreply.github.com"

// MaxCommitName is the longest commit name CleanCommitName keeps, in
// characters.
const MaxCommitName = 100

// ErrCommitName refuses a commit name CleanCommitName cannot keep.
var ErrCommitName = errors.New("users: commit name is invalid")

// CommitIdentity is the git author of every commit the server writes for
// u: a squash land of their review, a revert they start, a commit they
// make through the API. Their own email is never written into history
// unless they chose it.
//
// The name is the one they chose (CommitName), else their display name,
// else their handle. The email is the one they chose (CommitEmail) while
// it is still theirs to choose, else the default: their GitHub noreply
// address when they connected GitHub, so the commit links to that account
// on a mirror, else GitStack's noreply address for their handle on
// noreplyHost (NoreplyEmail). A chosen GitStack noreply follows the host,
// so a domain change moves it along; a chosen GitHub noreply needs the
// same GitHub account still connected; a chosen verified email must be in
// verified, the user's emails CommitEmails returns. A nil user has no
// identity: both are "".
func CommitIdentity(u *User, verified []string, noreplyHost string) (name, email string) {
	if u == nil {
		return "", ""
	}
	name = u.CommitName
	if name == "" {
		name = u.DisplayName
	}
	if name == "" {
		name = u.Handle
	}
	if chosen := chosenCommitEmail(u, verified, noreplyHost); chosen != "" {
		return name, chosen
	}
	return name, DefaultCommitEmail(u, noreplyHost)
}

// DefaultCommitEmail is the email of u's commits while they have chosen
// none: their GitHub noreply address when GitHub is connected, else
// GitStack's noreply address for their handle on noreplyHost. It is
// lowercased (NormalizeEmail), as every choice is, so a GitHub login with
// capitals still compares equal to its choice.
func DefaultCommitEmail(u *User, noreplyHost string) string {
	if u == nil {
		return ""
	}
	if gh := u.GitHubNoreply(); gh != "" {
		return NormalizeEmail(gh)
	}
	return NormalizeEmail(NoreplyEmail(u.Handle, noreplyHost))
}

// chosenCommitEmail is u's chosen commit email as the commit carries it,
// or "" when they chose none or it is no longer one of their choices.
func chosenCommitEmail(u *User, verified []string, noreplyHost string) string {
	if u.CommitEmail == "" {
		return ""
	}
	if h, ok := GitStackNoreplyHandle(u.CommitEmail); ok {
		if h == strings.ToLower(u.Handle) {
			return NoreplyEmail(u.Handle, noreplyHost)
		}
		return ""
	}
	if slices.Contains(CommitEmailChoices(u, verified, noreplyHost), NormalizeEmail(u.CommitEmail)) {
		return NormalizeEmail(u.CommitEmail)
	}
	return ""
}

// CommitEmailChoices are the emails u may author the server's commits as,
// the default (DefaultCommitEmail) first: GitStack's noreply address for
// their handle on noreplyHost, their GitHub noreply address when GitHub is
// connected, and each of verified (CommitEmails). Never a typed address.
// Each appears once, lowercased.
func CommitEmailChoices(u *User, verified []string, noreplyHost string) []string {
	if u == nil {
		return nil
	}
	var out []string
	add := func(email string) {
		if email = NormalizeEmail(email); email != "" && !slices.Contains(out, email) {
			out = append(out, email)
		}
	}
	add(DefaultCommitEmail(u, noreplyHost))
	add(NoreplyEmail(u.Handle, noreplyHost))
	add(u.GitHubNoreply())
	for _, e := range verified {
		add(e)
	}
	return out
}

// CommitEmails are the verified emails u may choose as their commit email:
// their stored emails (Store.Emails) that no other user holds
// (Store.EmailHeldByOthers, which keeps an address for its GitHub-verified
// holder against an OIDC provider's claim to it), that are no noreply
// address, GitHub's or any GitStack server's, and that git can carry as
// an author's email. A noreply address is offered only as the user's own
// (CommitEmailChoices): a stored one may be a GitHub account they have
// since disconnected, or one a provider vouched for that is someone
// else's.
func CommitEmails(ctx context.Context, s Store, ulid string) ([]string, error) {
	emails, err := s.Emails(ctx, ulid)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range emails {
		if IsNoreply(e.Address) || !authorEmailOK(NormalizeEmail(e.Address)) {
			continue
		}
		held, err := s.EmailHeldByOthers(ctx, ulid, NormalizeEmail(e.Address))
		if err != nil {
			return nil, err
		}
		if !held {
			out = append(out, NormalizeEmail(e.Address))
		}
	}
	return out, nil
}

// ResolveCommitIdentity is CommitIdentity for u with their verified emails
// read from s, when their choice needs them. A failed read is logged and
// authors the commit with the default email rather than failing the
// commit: the choice is a preference, the commit is the user's work.
func ResolveCommitIdentity(ctx context.Context, s Store, u *User, noreplyHost string) (name, email string) {
	if u == nil {
		return "", ""
	}
	var verified []string
	if needsVerified(u) && s != nil {
		var err error
		if verified, err = CommitEmails(ctx, s, u.ULID); err != nil {
			log.WarnContext(ctx, "commit identity: emails", "user", u.ULID, "err", err)
		}
	}
	return CommitIdentity(u, verified, noreplyHost)
}

// authorEmailOK reports whether git can carry email in an author line:
// not empty, and no space, "<", ">" or control character.
func authorEmailOK(email string) bool {
	if email == "" {
		return false
	}
	for _, r := range email {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '<' || r == '>' {
			return false
		}
	}
	return true
}

// needsVerified reports whether u's chosen commit email is one only their
// verified emails can confirm: neither empty nor one of their noreply
// addresses.
func needsVerified(u *User) bool {
	if u.CommitEmail == "" || strings.EqualFold(u.CommitEmail, u.GitHubNoreply()) {
		return false
	}
	_, gitstack := GitStackNoreplyHandle(u.CommitEmail)
	return !gitstack
}

// CleanCommitName is name as a commit's author name: trimmed, inner runs
// of space collapsed, at most MaxCommitName characters. ErrCommitName for
// one that is not UTF-8, has a control or format character (a direction
// override, a zero-width space), or has "<" or ">", which end a git
// author's name. "" stays "", the default.
func CleanCommitName(name string) (string, error) {
	if !utf8.ValidString(name) {
		return "", ErrCommitName
	}
	for _, r := range name {
		if (unicode.IsControl(r) && r != '\t') || unicode.Is(unicode.Cf, r) || r == '<' || r == '>' {
			return "", ErrCommitName
		}
	}
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > MaxCommitName {
		return "", ErrCommitName
	}
	return name, nil
}

// GitHubNoreply is the id-bearing GitHub noreply address of u's connected
// GitHub account, <id>+<login>@users.noreply.github.com, or "" when u has
// none.
func (u *User) GitHubNoreply() string {
	if u == nil || u.GitHubID == 0 || u.GitHubLogin == "" {
		return ""
	}
	return strconv.FormatInt(u.GitHubID, 10) + "+" + u.GitHubLogin + "@" + githubNoreplyDomain
}

// NoreplyEmail is GitStack's noreply address for handle on a server whose
// public host is host: <handle>@users.noreply.<host>, after GitHub's
// users.noreply.github.com. host is the public URL's host without its
// port (config.Config.NoreplyHost).
func NoreplyEmail(handle, host string) string {
	return handle + "@users.noreply." + host
}

// GitStackNoreplyHandle is the handle a GitStack noreply address names:
// for <handle>@users.noreply.<host>, on any host but GitHub's, the handle,
// lowercased. ok is false for any other email. The host is not checked,
// so an address from before a domain change still names its handle.
func GitStackNoreplyHandle(email string) (handle string, ok bool) {
	local, domain, found := strings.Cut(NormalizeEmail(email), "@")
	if !found || local == "" || domain == githubNoreplyDomain {
		return "", false
	}
	host, isNoreply := strings.CutPrefix(domain, "users.noreply.")
	if !isNoreply || host == "" {
		return "", false
	}
	return local, true
}

// IsNoreply reports whether email is a noreply address, GitHub's or any
// GitStack server's: one whose domain starts with "users.noreply.". Anyone
// can type one into git, so a commit authored with one is evidence of its
// owner, never of anyone else.
func IsNoreply(email string) bool {
	_, domain, ok := strings.Cut(NormalizeEmail(email), "@")
	return ok && strings.HasPrefix(domain, "users.noreply.")
}
