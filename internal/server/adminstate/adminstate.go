// Package adminstate is the query and audit-write core behind the operator
// views (/api/v1/admin/*). Every function takes its dependencies (a
// *db.Queries over the app database, the repo root) as arguments.
package adminstate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ErrRepoNotFound / ErrUserNotFound let the HTTP layer map to 404 and the CLI
// print a clean message instead of leaking sql.ErrNoRows.
var (
	ErrRepoNotFound = errors.New("repo not found")
	ErrUserNotFound = errors.New("user not found")
)

// RepoSummary is one row of the cross-repo listing.
type RepoSummary struct {
	Namespace     string `json:"namespace"`
	Name          string `json:"name"`
	Owner         string `json:"owner"`
	Visibility    string `json:"visibility"`
	DefaultBranch string `json:"default_branch"`
	Collaborators int    `json:"collaborators"`
	GHMirror      string `json:"gh_mirror"`
	CreatedAt     string `json:"created_at"`
	// Archived is true while the repo is archived (read-only).
	Archived bool `json:"archived,omitempty"`
}

// Collaborator pairs a resolved handle with its role on a repo.
type Collaborator struct {
	Handle string `json:"handle"`
	Role   string `json:"role"`
}

// ReviewLine is a compact open-review entry for repo detail.
type ReviewLine struct {
	ReviewID    string `json:"review_id"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Branch      string `json:"branch"`
	NeedsRebase bool   `json:"needs_rebase"`
}

// ReviewStats summarizes a repo's reviews by status, plus the open ones.
type ReviewStats struct {
	Open      int          `json:"open"`
	Landed    int          `json:"landed"`
	Abandoned int          `json:"abandoned"`
	OpenList  []ReviewLine `json:"open_list"`
}

// GitHubInfo is the inbound/mirror state pulled from the repo row + issue count.
type GitHubInfo struct {
	MirrorEnabled  bool   `json:"mirror_enabled"`
	Slug           string `json:"slug"` // owner/repo on GitHub, if linked
	LastMirrorAt   string `json:"last_mirror_at"`
	LastMirrorErr  string `json:"last_mirror_error"`
	OpenIssueCount int    `json:"open_issue_count"`
}

// RepoReport is the full single-repo view.
type RepoReport struct {
	RepoSummary
	CollaboratorList []Collaborator `json:"collaborator_list"`
	Reviews          ReviewStats    `json:"reviews"`
	GitHub           GitHubInfo     `json:"github"`
	DiskBytes        int64          `json:"disk_bytes"`
}

// RepoPullAction is the outcome of `repo pull` for one branch.
type RepoPullAction struct {
	Branch string `json:"branch"`
	Local  string `json:"local,omitempty"`
	GitHub string `json:"github,omitempty"`
	Action string `json:"action"`
}

// RepoPullReport is the per-branch result of pulling GitHub into GitStack.
type RepoPullReport struct {
	DryRun bool `json:"dry_run"`
	// DefaultBranch is the repo's default branch, which a pull never
	// forces (so clients don't offer --force for it).
	DefaultBranch string           `json:"default_branch"`
	Actions       []RepoPullAction `json:"actions"`
	// Tags is the per-tag result when the pull asked for tags too.
	Tags []RepoPullTagAction `json:"tags,omitempty"`
}

// RepoPullTagAction is the outcome of `repo pull --tags` for one tag:
// "created", "up-to-date", "conflict" (GitStack keeps its own) or
// "local-only" (GitHub lacks it).
type RepoPullTagAction struct {
	Tag    string `json:"tag"`
	Local  string `json:"local,omitempty"`
	GitHub string `json:"github,omitempty"`
	Action string `json:"action"`
}

// UserSummary is one row of the user listing.
type UserSummary struct {
	Handle    string `json:"handle"`
	ULID      string `json:"ulid"`
	Email     string `json:"email"`
	IsAdmin   bool   `json:"is_admin"`
	CreatedAt string `json:"created_at"`
	Devices   int    `json:"devices"`
	Sessions  int    `json:"sessions"`
	// LastSeenAt is the most recent last_seen_at across the user's devices,
	// or "" when no device has ever been seen (or the user has none).
	LastSeenAt string `json:"last_seen_at"`
	// GSVersion is the gs version of the user's most recently seen device
	// that reported one, or "" when none has.
	GSVersion string `json:"gs_version,omitempty"`
	// Disabled is whether a site admin has disabled the account.
	Disabled bool `json:"disabled"`
	// Methods are the sign-in methods the user has an identity for
	// ("github", "oidc", "passkey"), sorted; empty for none.
	Methods []string `json:"methods"`
	// LastSignInAt is the user's most recent browser sign-in (RFC 3339):
	// the latest of their identities' last use and their sessions' sign-in
	// times, "" when neither records one.
	LastSignInAt string `json:"last_sign_in_at,omitempty"`
}

// DeviceLine is a compact device entry for user detail.
type DeviceLine struct {
	Name       string `json:"name"`
	LastSeenAt string `json:"last_seen_at"`
	LastSeenIP string `json:"last_seen_ip"`
	// ClientVersion is the gs version the device last reported ("" when
	// it has made no API call since versions were recorded).
	ClientVersion string `json:"client_version,omitempty"`
}

// UserReport is the full single-user view.
type UserReport struct {
	UserSummary
	Tier       string       `json:"tier"` // billing tier, "free" when unset
	DeviceList []DeviceLine `json:"device_list"`
	// RecoveryCodes is the account's recovery code set: how many are
	// unused of how many, and when it was made. The codes themselves are
	// only ever hashes.
	RecoveryCodes RecoveryCodeFacts `json:"recovery_codes"`
	// Repos are the repos the user can reach (owned, granted, or their
	// orgs'), sorted by namespace and name, each with the user's role.
	Repos []UserRepo `json:"repos"`
}

// RecoveryCodeFacts counts a user's recovery codes: Total 0 is no set.
type RecoveryCodeFacts struct {
	Left      int    `json:"left"`
	Total     int    `json:"total"`
	CreatedAt string `json:"created_at,omitempty"`
}

// StatusReport holds the db/disk-derived server facts. Process-scoped facts
// (version, uptime) are added by the HTTP layer; direct mode reports only this.
type StatusReport struct {
	Repos    int `json:"repos"`
	Users    int `json:"users"`
	Admins   int `json:"admins"`
	Sessions int `json:"sessions"`
	// DB names the app database (db.Describe), DBSizeBytes its size on
	// disk, review data's and the storage tables' included; -1 when it
	// could not be read.
	DB          string `json:"db"`
	DBSizeBytes int64  `json:"db_size_bytes"`
}

// Repos is how the operator reports read the repos themselves: through the
// git side in the server. Like every operator read, none takes the repo
// lock.
type Repos interface {
	// ListReviews lists the repo's reviews matching f.
	ListReviews(ctx context.Context, repo gitserver.RepoID, f store.Filter) ([]*store.Review, error)
	// DiskBytes is every file's bytes under the repo on disk, scratch
	// included: the operator's view of what it occupies.
	DiskBytes(ctx context.Context, repo gitserver.RepoID) int64
}

// RepoID names the repo of row r to the git side.
func RepoID(r db.Repo) gitserver.RepoID {
	return gitserver.RepoIDFor(r.ID, r.Namespace, r.Name)
}

// ListRepos returns every repo with owner handle, collaborator count, and
// mirror status resolved.
func ListRepos(ctx context.Context, q *db.Queries) ([]RepoSummary, error) {
	rows, err := q.ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	handles, err := handleMap(ctx, q)
	if err != nil {
		return nil, err
	}
	counts, err := grantCounts(ctx, q)
	if err != nil {
		return nil, err
	}
	mirrors, err := mirrorHealthByRepo(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	out := make([]RepoSummary, 0, len(rows))
	for _, r := range rows {
		k := key(r.Namespace, r.Name)
		out = append(out, summarizeRepo(r, counts[k], handles, mirrors[k]))
	}
	sort.Slice(out, func(i, j int) bool {
		return key(out[i].Namespace, out[i].Name) < key(out[j].Namespace, out[j].Name)
	})
	return out, nil
}

// summarizeRepo builds one listing row from its registry row.
func summarizeRepo(r db.Repo, collaborators int, handles map[string]string, mirror mirrorHealth) RepoSummary {
	return RepoSummary{
		Namespace:     r.Namespace,
		Name:          r.Name,
		Owner:         handleOr(handles, r.OwnerULID),
		Visibility:    r.Visibility,
		DefaultBranch: r.DefaultBranch,
		Collaborators: collaborators,
		GHMirror:      mirrorStatus(r, mirror),
		CreatedAt:     r.CreatedAt,
		Archived:      r.ArchivedAt != "",
	}
}

// grantCounts is each repo's number of collaborator grants, keyed
// "ns/name".
func grantCounts(ctx context.Context, q *db.Queries) (map[string]int, error) {
	grants, err := q.ListAllRepoGrants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repo grants: %w", err)
	}
	counts := map[string]int{}
	for _, g := range grants {
		counts[key(g.Namespace, g.Name)]++
	}
	return counts, nil
}

// repoGrants is one repo's collaborator grants, owners first, as handles.
// A failed read reports no grants: this is an operator display, not an
// authz path.
func repoGrants(ctx context.Context, q *db.Queries, ns, name string, handles map[string]string) []Collaborator {
	rows, err := q.ListRepoGrants(ctx, db.ListRepoGrantsParams{Namespace: ns, Name: name})
	if err != nil {
		return nil
	}
	var out []Collaborator
	for _, role := range []string{"owner", "write", "read"} {
		for _, g := range rows {
			if g.Role == role {
				out = append(out, Collaborator{Handle: handleOr(handles, g.UserULID), Role: role})
			}
		}
	}
	return out
}

// RepoDetail returns the full view for one repo, its reviews and disk size
// read through repos. Returns ErrRepoNotFound when absent.
func RepoDetail(ctx context.Context, q *db.Queries, repos Repos, ns, name string) (*RepoReport, error) {
	r, err := q.GetRepo(ctx, db.GetRepoParams{Namespace: ns, Name: name})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRepoNotFound
		}
		return nil, fmt.Errorf("get repo: %w", err)
	}
	handles, err := handleMap(ctx, q)
	if err != nil {
		return nil, err
	}
	collabs := repoGrants(ctx, q, ns, name, handles)
	openIssues, err := q.CountOpenGitHubIssues(ctx, db.CountOpenGitHubIssuesParams{Namespace: ns, Name: name})
	if err != nil {
		return nil, fmt.Errorf("count open issues: %w", err)
	}
	refs, err := q.ListRepoMirrorRefStatus(ctx, db.ListRepoMirrorRefStatusParams{Namespace: ns, Name: name})
	if err != nil {
		return nil, fmt.Errorf("list mirror ref status: %w", err)
	}
	mirror := summarizeMirror(refs, r.DefaultBranch)

	if err := repo.Validate(ns, name); err != nil {
		return nil, fmt.Errorf("resolve repo path: %w", err)
	}
	reviews, err := repos.ListReviews(ctx, RepoID(r), store.Filter{Repo: ns + "/" + name})
	if err != nil {
		return nil, fmt.Errorf("list reviews: %w", err)
	}
	stats := summarizeReviews(reviews, handles)

	rep := &RepoReport{
		RepoSummary: RepoSummary{
			Namespace:     r.Namespace,
			Name:          r.Name,
			Owner:         handleOr(handles, r.OwnerULID),
			Visibility:    r.Visibility,
			DefaultBranch: r.DefaultBranch,
			Collaborators: len(collabs),
			GHMirror:      mirrorStatus(r, mirror),
			CreatedAt:     r.CreatedAt,
			Archived:      r.ArchivedAt != "",
		},
		CollaboratorList: collabs,
		Reviews:          stats,
		GitHub: GitHubInfo{
			MirrorEnabled:  r.GHMirrorEnabled,
			Slug:           ghSlug(r),
			LastMirrorAt:   mirror.At,
			LastMirrorErr:  mirror.Err,
			OpenIssueCount: int(openIssues),
		},
		DiskBytes: repos.DiskBytes(ctx, RepoID(r)),
	}
	return rep, nil
}

// ListUsers returns every user with device and session counts plus the most
// recent device last-seen time (one grouped query, not one per user).
func ListUsers(ctx context.Context, q *db.Queries) ([]UserSummary, error) {
	users, err := q.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	sessByUser, err := sessionCounts(ctx, q)
	if err != nil {
		return nil, err
	}
	signIns, err := signInFacts(ctx, q, sessByUser)
	if err != nil {
		return nil, err
	}
	devStats, err := q.ListUserDeviceStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("list device stats: %w", err)
	}
	statsByUser := make(map[string]db.ListUserDeviceStatsRow, len(devStats))
	for _, st := range devStats {
		statsByUser[st.UserULID] = st
	}
	out := make([]UserSummary, 0, len(users))
	for _, u := range users {
		st := statsByUser[u.ULID]
		out = append(out, UserSummary{
			Handle:     u.Handle,
			ULID:       u.ULID,
			Email:      u.Email,
			IsAdmin:    u.IsAdmin,
			CreatedAt:  u.CreatedAt,
			Devices:    int(st.DeviceCount),
			Sessions:   sessByUser[u.ULID].count,
			LastSeenAt: st.LastSeenAt,
			GSVersion:  st.GSVersion,

			Disabled:     u.Disabled,
			Methods:      signIns[u.ULID].methods,
			LastSignInAt: signIns[u.ULID].last,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
	return out, nil
}

// UserDetail returns the full view for one user. Returns ErrUserNotFound when
// absent.
func UserDetail(ctx context.Context, q *db.Queries, handle string) (*UserReport, error) {
	u, err := q.GetUserByHandle(ctx, handle)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("get user: %w", err)
	}
	devices, err := q.ListDevicesByUser(ctx, u.ULID)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	sessByUser, err := sessionCounts(ctx, q)
	if err != nil {
		return nil, err
	}
	signIns, err := signInFacts(ctx, q, sessByUser)
	if err != nil {
		return nil, err
	}
	lines := make([]DeviceLine, 0, len(devices))
	lastSeen := ""
	for _, d := range devices {
		lines = append(lines, DeviceLine{
			Name: d.Name, LastSeenAt: d.LastSeenAt, LastSeenIP: d.LastSeenIP,
			ClientVersion: d.LastClientVersion,
		})
		// RFC3339 UTC strings order lexicographically, so max is a compare.
		if d.LastSeenAt > lastSeen {
			lastSeen = d.LastSeenAt
		}
	}
	// A user's plan is keyed by their own handle; no row means free.
	tier, err := plans.TierFor(ctx, q, u.Handle)
	if err != nil {
		return nil, fmt.Errorf("get plan: %w", err)
	}
	codes, err := q.RecoveryCodeStatus(ctx, u.ULID)
	if err != nil {
		return nil, fmt.Errorf("count recovery codes: %w", err)
	}
	repos, err := userRepos(ctx, q, u.ULID)
	if err != nil {
		return nil, err
	}
	return &UserReport{
		UserSummary: UserSummary{
			Handle:     u.Handle,
			ULID:       u.ULID,
			Email:      u.Email,
			IsAdmin:    u.IsAdmin,
			CreatedAt:  u.CreatedAt,
			Devices:    len(devices),
			Sessions:   sessByUser[u.ULID].count,
			LastSeenAt: lastSeen,

			Disabled:     u.Disabled,
			Methods:      signIns[u.ULID].methods,
			LastSignInAt: signIns[u.ULID].last,
		},
		Tier:       string(tier),
		DeviceList: lines,
		RecoveryCodes: RecoveryCodeFacts{
			Left: int(codes.Unused), Total: int(codes.Total), CreatedAt: codes.CreatedAt,
		},
		Repos: repos,
	}, nil
}

// ServerStatus computes the database-derived server facts; dbName names
// the database for the report (db.Describe). The table sizes are one
// counting read, not three listings: the admin health snapshot takes them
// every 30 seconds.
func ServerStatus(ctx context.Context, q *db.Queries, dbName string) (StatusReport, error) {
	n, err := q.ServerCounts(ctx)
	if err != nil {
		return StatusReport{}, fmt.Errorf("count repos, users and sessions: %w", err)
	}
	size, err := q.DatabaseSize(ctx)
	if err != nil {
		size = -1
	}
	return StatusReport{
		Repos:       int(n.Repos),
		Users:       int(n.Users),
		Admins:      int(n.Admins),
		Sessions:    int(n.Sessions),
		DB:          dbName,
		DBSizeBytes: size,
	}, nil
}

// --- helpers ---

func key(ns, name string) string { return ns + "/" + name }

// handleMap returns ULID -> handle for owner/collaborator/author resolution.
func handleMap(ctx context.Context, q *db.Queries) (map[string]string, error) {
	users, err := q.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	m := make(map[string]string, len(users))
	for _, u := range users {
		m[u.ULID] = u.Handle
	}
	return m, nil
}

// handleOr returns the handle for ulid, falling back to the raw ULID so an
// orphaned reference is still legible rather than blank.
func handleOr(handles map[string]string, ulid string) string {
	if ulid == "" {
		return ""
	}
	if h, ok := handles[ulid]; ok {
		return h
	}
	return ulid
}

// sessionCounts returns ULID -> the user's stored sessions (sessionStats).
func sessionCounts(ctx context.Context, q *db.Queries) (map[string]sessionStats, error) {
	sessions, err := q.ListSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	m := map[string]sessionStats{}
	for _, s := range sessions {
		st := m[s.UserULID]
		st.count++
		st.lastAuth = max(st.lastAuth, s.AuthedAt)
		m[s.UserULID] = st
	}
	return m, nil
}

// sessionStats is one user's stored sessions: how many, and the latest
// sign-in among them (unix seconds, 0 for none recorded).
type sessionStats struct {
	count    int
	lastAuth int64
}

// userSignIn is how a user signs in, for the users table: their methods
// and their latest sign-in.
type userSignIn struct {
	methods []string
	last    string
}

// signInFacts reads every user's sign-in methods and latest sign-in: the
// later of an identity's last use and a session's sign-in time (sessions
// counts them). A dev login or a recovery has no identity, so only its
// session records it.
func signInFacts(ctx context.Context, q *db.Queries, sessions map[string]sessionStats) (map[string]userSignIn, error) {
	uses, err := q.ListIdentityUses(ctx)
	if err != nil {
		return nil, fmt.Errorf("list identity uses: %w", err)
	}
	out := map[string]userSignIn{}
	for _, u := range uses {
		si := out[u.UserULID]
		si.methods = append(si.methods, u.Method)
		// RFC3339 UTC strings order lexicographically, so max is a compare.
		si.last = max(si.last, u.LastUsedAt)
		out[u.UserULID] = si
	}
	for uid, st := range sessions {
		if st.lastAuth <= 0 {
			continue
		}
		si := out[uid]
		si.last = max(si.last, time.Unix(st.lastAuth, 0).UTC().Format(time.RFC3339))
		out[uid] = si
	}
	return out, nil
}

// mirrorHealth is one repo's GitHub mirror health, read from its per-branch
// status rows: the record the repo banner and `gs repo mirror-status` read.
// The repo-level gh_last_mirror_* columns are not used: they are written only
// by a push GitStack makes, so a repo found already in sync reads as never
// mirrored, and they keep only the latest push, so a later success on one
// branch hides a failure on another.
type mirrorHealth struct {
	// Refs counts the branches with a status row; zero means nothing has
	// been confirmed on GitHub yet.
	Refs int
	// At is the newest status time across the branches.
	At string
	// Err is a failing branch's error, the default branch's when it is one
	// of them, with any URL credentials redacted; "" when none fail.
	Err string
}

// mirrorHealthByRepo reads the mirror health of repos in one query, keyed
// "ns/name". Repos with no status rows are absent.
func mirrorHealthByRepo(ctx context.Context, q *db.Queries, repos []db.Repo) (map[string]mirrorHealth, error) {
	rows, err := q.ListAllRepoMirrorRefStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("list mirror ref status: %w", err)
	}
	byRepo := map[string][]db.RepoMirrorRef{}
	for _, r := range rows {
		k := key(r.Namespace, r.Name)
		byRepo[k] = append(byRepo[k], r)
	}
	out := make(map[string]mirrorHealth, len(byRepo))
	for _, r := range repos {
		k := key(r.Namespace, r.Name)
		if refs, ok := byRepo[k]; ok {
			out[k] = summarizeMirror(refs, r.DefaultBranch)
		}
	}
	return out, nil
}

// summarizeMirror reduces one repo's per-branch status rows to its health.
func summarizeMirror(refs []db.RepoMirrorRef, defaultBranch string) mirrorHealth {
	h := mirrorHealth{Refs: len(refs)}
	for _, r := range refs {
		h.At = max(h.At, r.At)
		if r.Error != "" && (h.Err == "" || r.Ref == "refs/heads/"+defaultBranch) {
			h.Err = redact.URLCreds(r.Error)
		}
	}
	return h
}

// mirrorStatus reduces the repo's GitHub mirror state to a one-word status.
// An archived repo's mirror is "paused": githubapp pushes nothing for it, so
// an error recorded before the archive (GitHub refusing a push because its
// side is archived too, say) can never clear and needs no action.
func mirrorStatus(r db.Repo, h mirrorHealth) string {
	switch {
	case !r.GHMirrorEnabled:
		return "off"
	case r.ArchivedAt != "":
		return "paused"
	case h.Err != "":
		return "error"
	case h.Refs > 0:
		return "ok"
	default:
		return "pending"
	}
}

// ghSlug returns the GitHub owner/repo slug when the repo is linked.
func ghSlug(r db.Repo) string {
	if r.GHOwner == "" || r.GHRepo == "" {
		return ""
	}
	return r.GHOwner + "/" + r.GHRepo
}

// summarizeReviews buckets reviews by status and lists the open ones.
func summarizeReviews(reviews []*store.Review, handles map[string]string) ReviewStats {
	var st ReviewStats
	for _, r := range reviews {
		switch r.Status {
		case store.StatusOpen:
			st.Open++
			st.OpenList = append(st.OpenList, ReviewLine{
				ReviewID:    r.ReviewID,
				Title:       r.Title,
				Author:      handleOr(handles, r.AuthorULID),
				Branch:      r.BranchName,
				NeedsRebase: r.NeedsRebase,
			})
		case store.StatusLanded:
			st.Landed++
		case store.StatusAbandoned:
			st.Abandoned++
		}
	}
	return st
}
