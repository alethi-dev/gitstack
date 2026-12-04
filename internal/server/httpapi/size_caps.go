package httpapi

// Server-side size caps for the git transport (#197). The SQLite database and
// every bare repository share one data volume, so pack size cannot be left to
// the reverse proxy alone: an oversized push or import fills the volume and
// takes sessions, signup, and every other SQLite write down with it. Both caps
// are opt-in (config.LimitsConfig; zero = unlimited) and enforced here in the
// app so they hold regardless of proxy configuration.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// storageCounter is this server's storage counter: one number for the
// operator cap here and the per-tier plan caps (#215), so they can never
// disagree about a repository's size. The value is rebuilt per call (it is
// just its dependencies) but carries the server's one sizeCache, so the TTL
// and every Invalidate apply across the whole server rather than per
// request. The cache also memoizes namespace rollups: invalidating a repo
// drops its namespace's total too, so a push refreshes both the per-repo cap
// and the pool rather than leaving the wider gate stale for a TTL. Mirrors
// memberCounter.
//
// Since #303 the gates read the sizes the git side reports
// (storage.Counter.Reported); the git side measures (Lifecycle.MeasureRepo)
// only the repos with no report yet, and the cache serves those, so every
// invalidation below still matters for them.
func (s *Server) storageCounter() storage.Counter {
	c := storage.Counter{Repos: s.repos, Cache: s.sizeCache}
	if s.lifecycle != nil {
		c.Measure = storage.GitMeasurer{Git: s.lifecycle, Repos: s.repos}
	}
	if s.sizeReports != nil {
		c.Reported = s.sizeReports
	}
	return c
}

// deleteOnlyPushAllowance is the most receive-pack input still admitted when
// a repository is at or over its size cap, so deletion-only pushes keep
// working and a capped repo's branches can still be pruned (#197). A
// delete-only push carries ref-update commands and no pack data, far under
// this. Fitting inside the allowance is necessary but NOT sufficient:
// handleRPC buffers the body and admits it only when deleteOnlyCommands
// confirms every ref update in it is a deletion, so the allowance is never a
// side door for small content pushes into an at-cap repo.
const deleteOnlyPushAllowance int64 = 64 << 10 // 64 KiB

// maxPushPreambleBytes is the slack handleRPC grants a capped push's body on
// top of the effective pack cap, covering the non-pack sections of a
// receive-pack request (ref-update commands, shallow lines, push options: on
// the order of 150 bytes per ref, so this is room for thousands of updates
// in one push). It exists because receive.maxInputSize bounds only the pack
// stream; without a whole-body bound a chunked request could stream an
// unbounded command section.
const maxPushPreambleBytes int64 = 1 << 20 // 1 MiB

// deleteOnlyCommands reports whether body is a well-formed git-receive-pack
// request whose command section contains at least one ref update and only
// deletions (every command's new object id all zeros). Used by handleRPC to
// admit a push into an at-or-over-cap repository: deletions cannot grow the
// repo, anything else must be refused. Parsing is deliberately strict; a
// section this code cannot positively identify as pure deletions (a push
// certificate, a truncated body, an unknown line) reports false and the
// push is refused rather than admitted on trust.
//
// The command section is a sequence of pkt-lines terminated by a flush-pkt
// ("0000"): optional "shallow <oid>" lines, then one command per line as
// "<old-oid> <new-oid> <refname>", the first optionally carrying a
// NUL-separated capability list. Whatever follows the flush-pkt (push
// options, a pack) is git's to validate; with every command a deletion no
// ref can be created and receive.maxInputSize still bounds the remainder.
func deleteOnlyCommands(body []byte) bool {
	rest := body
	sawDelete := false
	for {
		if len(rest) < 4 {
			return false // no flush-pkt: truncated or not pkt-line data
		}
		n, err := strconv.ParseUint(string(rest[:4]), 16, 16)
		if err != nil {
			return false
		}
		if n == 0 { // flush-pkt ends the command section
			return sawDelete
		}
		if n < 4 || int(n) > len(rest) {
			return false // reserved length or line overruns the body
		}
		line := bytes.TrimSuffix(rest[4:n], []byte("\n"))
		rest = rest[n:]
		if bytes.HasPrefix(line, []byte("shallow ")) {
			continue
		}
		// The first command carries "\x00<capabilities>"; drop that part.
		if i := bytes.IndexByte(line, 0); i >= 0 {
			line = line[:i]
		}
		fields := bytes.Split(line, []byte(" "))
		if len(fields) != 3 || len(fields[2]) == 0 {
			return false
		}
		if !isHexObjectID(fields[0]) || !isHexObjectID(fields[1]) {
			return false
		}
		if !isZeroObjectID(fields[1]) {
			return false // a create or update: content push
		}
		sawDelete = true
	}
}

// isHexObjectID reports whether b is a full lowercase-hex object id (SHA-1
// or SHA-256 sized), the only forms git writes in a command section.
func isHexObjectID(b []byte) bool {
	if len(b) != 40 && len(b) != 64 {
		return false
	}
	for _, c := range b {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isZeroObjectID reports whether b is the all-zeros object id git uses as
// the new id of a ref deletion.
func isZeroObjectID(b []byte) bool {
	for _, c := range b {
		if c != '0' {
			return false
		}
	}
	return len(b) > 0
}

// overRepoCap says a repository is at or over a per-repo ceiling, and which
// one.
//
// TWO CAPS, ONE BUDGET (#215). Two independent per-repo ceilings apply and
// the TIGHTER one binds:
//
//   - The OPERATOR cap (GITSTACK_MAX_REPO_BYTES) protects this server's
//     shared volume. It applies to every repo on the node regardless of plan
//     and has no admin bypass, because it is about physical capacity.
//   - The PLAN cap (plans.Entitlements.MaxRepoStorageBytes) is the plan's
//     fair-use ceiling: Free 500 MiB, Pro 2 GiB, Enterprise unlimited. It
//     only applies when GITSTACK_PLAN_ENFORCE is on, and site admins bypass
//     it, like every other plan gate.
//
// They are reported separately because the remedy differs: an operator cap
// is "ask the operator", a plan cap is "email us". overCap carries which one
// bound so the refusal can say so.
type overRepoCap struct {
	plan  bool  // true: plan entitlement; false: operator config
	limit int64 // the cap that bound
	used  int64 // measured on-disk size
}

// over reports how far past the binding cap the repository is.
func (o overRepoCap) over() int64 { return o.used - o.limit }

// planRepoCapBytes is the per-repo storage cap ns's plan grants, or 0 for
// "no plan cap applies" (enforcement off, unlimited tier, or an admin
// caller). Zero means unlimited here, matching the operator cap's convention
// in the same function.
//
// adminBypass is threaded in rather than read from a request because the
// background GitHub-sync callers have no request. They pass false: an
// unattended fetch is nobody's admin action, and letting it bypass the cap
// would make "mirror a huge GitHub repo" the way around a plan limit.
func (s *Server) planRepoCapBytes(ctx context.Context, ns string, adminBypass bool) int64 {
	if !s.planEnforced() || adminBypass {
		return 0
	}
	limit := s.entitlementsForNamespace(ctx, ns).MaxRepoStorageBytes
	if limit == plans.Unlimited || limit <= 0 {
		return 0
	}
	return limit
}

// receivePackCap computes the effective input cap in bytes for a write into
// ns/name: the configured per-push pack cap, tightened to
// the repository's remaining budget under whichever per-repo ceiling is
// tighter (see overRepoCap). capBytes 0 means unlimited. A non-nil over
// reports that the repository is already at or over a ceiling, in which case
// content pushes must be refused and only deleteOnlyPushAllowance admitted
// (handleRPC applies that).
//
// adminBypass waives the PLAN cap only; the operator cap is physical and has
// no bypass.
//
// The budget is admission-checked, not reserved: concurrent pushes each see
// the same remaining budget, so a repo near its cap can overshoot by at most
// defaultGitMaxPerRepo in-flight packs (each within the effective cap it was
// granted) plus one storage.TTL of cache staleness before admissions see it
// over cap and refuse. Reserving budget up front would need the declared
// body size, which chunked pushes do not send. The overshoot is bounded and
// accepted; the free-space low-water mark (#198) backstops the volume
// itself.
func (s *Server) receivePackCap(ctx context.Context, ns, name string, adminBypass bool) (capBytes int64, over *overRepoCap) {
	capBytes = s.cfg.Limits.MaxPackBytes

	// One measurement serves both caps; it is the reported size (or the
	// cached walk), so naming two ceilings costs no extra walk.
	var size int64
	measured := false
	sizeOf := func() int64 {
		if !measured {
			size = s.storageCounter().RepoBytesAt(ctx, ns, name)
			measured = true
		}
		return size
	}

	// Check the tighter ceiling first so the message names the cap the user
	// actually has to act on.
	type ceiling struct {
		limit int64
		plan  bool
	}
	var ceilings []ceiling
	if v := s.cfg.Limits.MaxRepoBytes; v > 0 {
		ceilings = append(ceilings, ceiling{limit: v, plan: false})
	}
	if v := s.planRepoCapBytes(ctx, ns, adminBypass); v > 0 {
		ceilings = append(ceilings, ceiling{limit: v, plan: true})
	}
	for _, c := range ceilings {
		budget := c.limit - sizeOf()
		if budget <= 0 {
			// Already at or over: report the LOWER of any busted ceilings, so
			// a repo over both is told about the one that binds.
			if over == nil || c.limit < over.limit {
				over = &overRepoCap{plan: c.plan, limit: c.limit, used: sizeOf()}
			}
			continue
		}
		if capBytes == 0 || budget < capBytes {
			capBytes = budget
		}
	}
	if over != nil {
		return 0, over
	}
	return capBytes, nil
}

// repoOverCapAPIMsg is the JSON-API phrasing of the over-cap refusal, for
// the explicit repair pull. Same facts as the transport's plain-text body,
// one sentence: which cap, the measured size, and the remedy.
func repoOverCapAPIMsg(s *Server, over *overRepoCap) string {
	if over == nil {
		return "this repository is at its size limit"
	}
	if over.plan {
		return fmt.Sprintf(
			"this repository is %s, over your plan's per-repository storage limit of %s (%s over); %s, or shrink the repository",
			billing.FormatBytes(over.used), billing.FormatBytes(over.limit), billing.FormatBytes(over.over()), fairUseRemedy)
	}
	return fmt.Sprintf(
		"this repository is %s, over this server's repository size limit of %s (%s over); ask the operator to raise GITSTACK_MAX_REPO_BYTES or shrink the repository",
		billing.FormatBytes(over.used), billing.FormatBytes(over.limit), billing.FormatBytes(over.over()))
}

// writeRepoOverSizeCap refuses a content push into a repository that is
// already at its size cap (deletion-sized pushes are admitted instead; see
// handleRPC). Plain text: the git CLI surfaces plain response bodies
// verbatim (the 503 slot-limit precedent in acquireGitSlot).
//
// The body names WHICH cap was hit, the repository's measured size, and how
// far over it is, because the remedy is different for each: a plan cap is
// fixed by upgrading or shrinking, an operator cap only by the operator.
func (s *Server) writeRepoOverSizeCap(w http.ResponseWriter, over *overRepoCap) {
	if over == nil { // defensive: no cap identified, keep the generic wording
		http.Error(w, "gitstack: this repository is at its size limit, so the push was refused.\n",
			http.StatusRequestEntityTooLarge)
		return
	}
	remedy := "Ask the operator to raise GITSTACK_MAX_REPO_BYTES or shrink the repository (content pushes cannot reduce its size).\n"
	which := "this server's repository size limit"
	if over.plan {
		which = "your plan's per-repository storage limit"
		remedy = "Email " + plans.ContactEmail + " to raise the limit, or shrink the repository (content pushes cannot reduce its size).\n"
	}
	http.Error(w, fmt.Sprintf(
		"gitstack: this repository is %s, which is over %s of %s (%s over), so the push was refused.\n"+
			"Branch deletions are still accepted. %s",
		billing.FormatBytes(over.used), which, billing.FormatBytes(over.limit), billing.FormatBytes(over.over()), remedy),
		http.StatusRequestEntityTooLarge)
}

// writePushOverSizeCap refuses a push whose declared body size exceeds the
// effective cap, naming both numbers so the pusher knows what to shrink.
func writePushOverSizeCap(w http.ResponseWriter, pushBytes, capBytes int64) {
	http.Error(w, fmt.Sprintf(
		"gitstack: this push is %s, which is over the %s this server allows for a single push to this repository, so it was refused.\n"+
			"Split the push into smaller pieces or ask the operator to raise the limit.\n",
		billing.FormatBytes(pushBytes), billing.FormatBytes(capBytes)), http.StatusRequestEntityTooLarge)
}

// repoTooLargeError reports a GitHub import whose on-disk size exceeds the
// per-repo cap. Typed so the import handler can map it to 413 repo_too_large
// instead of the generic 502 github_import.
//
// plan carries WHICH ceiling bound, the same distinction overRepoCap makes on
// the push path and for the same reason: telling a Free user to go ask the
// operator about GITSTACK_MAX_REPO_BYTES when their plan is what refused them
// is both wrong and unactionable.
type repoTooLargeError struct {
	size, limit int64
	plan        bool
	// reported marks a size GitHub told us rather than one measured on disk.
	reported bool
}

func (e *repoTooLargeError) Error() string {
	subject := "the repository is " + billing.FormatBytes(e.size) + " on disk"
	if e.reported {
		subject = "GitHub reports this repository as " + billing.FormatBytes(e.size)
	}
	if e.plan {
		return fmt.Sprintf("%s, which is over your plan's per-repository storage limit of %s; %s",
			subject, billing.FormatBytes(e.limit), fairUseRemedy)
	}
	return fmt.Sprintf("%s, which is over this server's repository size limit of %s",
		subject, billing.FormatBytes(e.limit))
}

// repoOverReportedSize reports whether a GitHub-reported repository size
// (sizeKB, in kibibytes as returned by GitHub's repo API) is already over
// maxRepoBytes, so an oversized GitHub import can be refused before any
// clone touches the shared data volume (#197). sizeKB <= 0 means the
// provider did not report a size (e.g. local/dev mode, or GitHub rounding a
// sub-KiB repo down to zero); the check is skipped and importBareRepo's own
// checks remain the backstop. maxRepoBytes <= 0 means the cap is disabled.
func repoOverReportedSize(sizeKB, maxRepoBytes int64) bool {
	return maxRepoBytes > 0 && sizeKB > 0 && sizeKB*1024 > maxRepoBytes
}

// importCap is the EFFECTIVE per-repo ceiling for a GitHub import: ONE
// number, deliberately, so the mid-clone watchdog and the post-clone check
// cannot desynchronise the way two independent parameters could. It carries
// the labelling alongside it because the number alone cannot say whether the
// operator's cap or the user's plan bound, and the remedy differs.
//
// bytes 0 means unlimited, the same convention receivePackCap and
// planRepoCapBytes use.
type importCap struct {
	bytes int64
	plan  bool
}

// tooLarge builds the refusal for a measured size, preserving which ceiling
// bound so the message names the right remedy.
func (c importCap) tooLarge(size int64) *repoTooLargeError {
	return &repoTooLargeError{size: size, limit: c.bytes, plan: c.plan}
}

// tooLargeReported is tooLarge for the PRE-CLONE check, where the size is
// GitHub's own report rather than something measured on disk. Same ceiling
// and same remedy; only the provenance of the number differs, and saying so
// matters because GitHub can under-report the true mirror size.
func (c importCap) tooLargeReported(size int64) *repoTooLargeError {
	e := c.tooLarge(size)
	e.reported = true
	return e
}

// effectiveImportCap is the tighter of the operator cap and ns's plan
// per-repo cap. Both default to 0 = unlimited, so an unset GITSTACK_MAX_REPO_
// BYTES (the shipping default) leaves the plan cap in force rather than
// disabling everything, which is exactly the bypass this closes: before
// #215's enforcement, an import was bounded by the operator cap alone.
//
// adminBypass waives only the PLAN half; the operator cap is physical and
// keeps no bypass here, matching receivePackCap.
func (s *Server) effectiveImportCap(ctx context.Context, ns string, adminBypass bool) importCap {
	limit, isPlan := tighterCap(s.cfg.Limits.MaxRepoBytes, s.planRepoCapBytes(ctx, ns, adminBypass))
	return importCap{bytes: limit, plan: isPlan}
}

// importOverNamespacePool reports whether importing a repository of
// incomingBytes would put ns past its plan storage pool, and the refusal to
// print if so.
//
// This is the check NO per-repo ceiling can stand in for: a repository well
// inside the per-repo cap can still be the one that exhausts the pool. It
// runs before the clone so an import that cannot fit never touches the
// shared volume.
//
// FAILS OPEN in every uncertain case, matching every other gate in this
// stack: enforcement off, no plan cap (Unlimited or unset), a site admin, a
// size GitHub did not report, or a namespace whose current usage cannot be
// measured all return "not over". A failed directory read must never be the
// reason an import is refused.
func (s *Server) importOverNamespacePool(ctx context.Context, ns string, incomingBytes int64, adminBypass bool) (string, bool) {
	if !s.planEnforced() || adminBypass || incomingBytes <= 0 {
		return "", false
	}
	pool := s.entitlementsForNamespace(ctx, ns).MaxStorageBytes
	if pool == plans.Unlimited || pool <= 0 {
		return "", false
	}
	current, err := s.storageCounter().NamespaceBytes(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "namespace storage incomplete; import pool check fails open", "ns", ns, "err", err)
		return "", false
	}
	projected := current + incomingBytes
	if projected <= pool {
		return "", false
	}
	return fmt.Sprintf(
		"importing this repository would put the namespace at %s, over its plan storage quota of %s (%s over); "+
			"%s, or delete repositories to make room",
		billing.FormatBytes(projected), billing.FormatBytes(pool), billing.FormatBytes(projected-pool), fairUseRemedy), true
}

// tighterCap returns the binding ceiling of two, treating 0 as UNLIMITED on
// both sides so combining a disabled cap with an active one can never
// disable the active one (nor invent a cap where neither exists). It also
// reports whether the PLAN ceiling is the one that bound, which is what the
// refusal wording keys off.
//
// Ties go to the operator cap: when both are the same number the limit is
// physical as much as it is policy, and "ask the operator" is the honest
// remedy for a number the user cannot buy their way past.
func tighterCap(operator, plan int64) (limit int64, isPlan bool) {
	switch {
	case operator <= 0 && plan <= 0:
		return 0, false
	case operator <= 0:
		return plan, true
	case plan <= 0:
		return operator, false
	case plan < operator:
		return plan, true
	default:
		return operator, false
	}
}

// lanePushCap tightens a push's pack cap for a pusher without write on the
// repo, who can only be pushing into their own lane: one lane push is capped
// at laneCap (GITSTACK_LANE_MAX_PUSH_BYTES, 0 = off), while members keep the
// plan's pack cap. packCap 0 means no cap.
func lanePushCap(packCap, laneCap int64, u *users.User, rec *registry.Repo) int64 {
	if laneCap <= 0 || authz.CanWrite(u, rec) {
		return packCap
	}
	if packCap == 0 || laneCap < packCap {
		return laneCap
	}
	return packCap
}
