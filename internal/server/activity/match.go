package activity

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Commits mode counts a commit for the user whose email authored it
// (docs/design/2026-10-12-contribution-chart.md, "Whose commit it is").
// This file is the one place that decides whose email is whose.

// noreplyDomain is GitHub's private commit email domain.
const noreplyDomain = "@users.noreply.github.com"

// CommitUser is what ties commits to a user: their account email, their
// other verified emails, and GitHub identity, and the zone their commit
// days are bucketed in.
type CommitUser struct {
	ULID        string
	Handle      string
	Email       string
	GitHubID    int64
	GitHubLogin string
	TimeZone    string
	// Emails are the user's verified emails (user_emails, the verified
	// emails GitHub reported at their last sign-in), Email usually among them.
	Emails []string
}

// commitKey is the key an author email matches on. Emails compare
// without case, and GitHub's id-bearing noreply form
// (<id>+<login>@users.noreply.github.com) matches on the id alone, since
// the login in it may be one the user has since renamed. "" for an empty
// email.
func commitKey(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if local, ok := strings.CutSuffix(email, noreplyDomain); ok {
		if id, _, found := strings.Cut(local, "+"); found {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
				return "github:" + id
			}
		}
	}
	return email
}

// commitKeys are the keys of u's commit emails: their account email,
// their other verified emails, and for a GitHub-linked user both GitHub noreply forms,
// <id>+<login>@users.noreply.github.com and <login>@users.noreply.github.com.
// The login is the stored GitHub login, or the handle when none is stored
// (the handle is the GitHub login at signup).
//
// A GitStack noreply address is never a key, even one a provider vouched
// for: only the server writes those, so a commit authored with one counts
// only where the server says it wrote it (MatchServerWritten).
func commitKeys(u CommitUser) []string {
	var keys []string
	add := func(email string) {
		if _, gitstack := users.GitStackNoreplyHandle(email); gitstack {
			return
		}
		if k := commitKey(email); k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	add(u.Email)
	for _, e := range u.Emails {
		add(e)
	}
	if u.GitHubID != 0 {
		login := u.GitHubLogin
		if login == "" {
			login = u.Handle
		}
		if login != "" {
			add(strconv.FormatInt(u.GitHubID, 10) + "+" + login + noreplyDomain)
			add(login + noreplyDomain)
		}
	}
	return keys
}

// Directory matches commit author emails to users. Build one per index
// run (NewDirectory), so it sees the users' current emails and zones.
type Directory struct {
	byKey  map[string]int // index into users; ambiguous for a key two users claim
	byULID map[string]int
	users  []matched
}

type matched struct {
	ulid   string
	handle string // lowercased
	loc    *time.Location
}

const ambiguous = -1

// NewDirectory indexes users' commit emails. An email two users claim
// matches neither.
func NewDirectory(users []CommitUser) *Directory {
	d := &Directory{byKey: map[string]int{}, byULID: map[string]int{}}
	for _, u := range users {
		if u.ULID == "" {
			continue
		}
		loc, err := LoadZone(u.TimeZone)
		if err != nil {
			loc = time.UTC
		}
		i := len(d.users)
		d.users = append(d.users, matched{ulid: u.ULID, handle: strings.ToLower(u.Handle), loc: loc})
		d.byULID[u.ULID] = i
		for _, k := range commitKeys(u) {
			if prev, seen := d.byKey[k]; seen && prev != i {
				d.byKey[k] = ambiguous
				continue
			}
			d.byKey[k] = i
		}
	}
	return d
}

// Zone returns the zone of the user with userULID; known is false for no
// such user.
func (d *Directory) Zone(userULID string) (loc *time.Location, known bool) {
	i, ok := d.byULID[userULID]
	if !ok {
		return nil, false
	}
	return d.users[i].loc, true
}

// Match returns the user who authored a commit with email, and the zone
// their days are in. ok is false for an email no user, or more than one,
// claims.
func (d *Directory) Match(email string) (userULID string, loc *time.Location, ok bool) {
	k := commitKey(email)
	if k == "" {
		return "", nil, false
	}
	i, found := d.byKey[k]
	if !found || i == ambiguous {
		return "", nil, false
	}
	return d.users[i].ulid, d.users[i].loc, true
}

// MatchServerWritten returns the user a commit authored with a GitStack
// noreply address counts for: writtenFor, the user the server recorded
// writing it for (server_commits), when the address names their handle,
// <handle>@users.noreply.<host> on any host, so a domain change keeps the
// commits written before it. ok is false for any other email, a commit the
// server did not write (writtenFor ""), or one it wrote for someone else:
// anyone can type a GitStack noreply address into git.
func (d *Directory) MatchServerWritten(email, writtenFor string) (userULID string, loc *time.Location, ok bool) {
	handle, gitstack := users.GitStackNoreplyHandle(email)
	if !gitstack || writtenFor == "" {
		return "", nil, false
	}
	i, known := d.byULID[writtenFor]
	if !known || d.users[i].handle != handle {
		return "", nil, false
	}
	return d.users[i].ulid, d.users[i].loc, true
}
