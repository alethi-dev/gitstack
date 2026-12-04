package adminhealth

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Roll-up thresholds. A check is WARN at the first bound and FAIL at the
// second; everything below the WARN bound is OK.
const (
	// The storage check judges the free space of the disk the repo caches
	// are on, never its percentage used: on a host whose disk is shared
	// (Railway), the disk's size and use are the host's, and other
	// tenants fill it. It FAILs under twice the low-water mark
	// (GITSTACK_MIN_FREE_BYTES), where writes stop, or under
	// DiskFailFloorBytes with the guard off, and WARNs once free space
	// cannot hold what the caches may still grow into before eviction
	// starts, plus that floor.
	DiskFailFloorBytes = 1 << 30
	// CacheOverBudgetPct is how far past their budget the repo caches may
	// grow before the storage check warns: the core evicts idle caches
	// down to the budget, so caches that stay past it are caches in use
	// that eviction cannot take.
	CacheOverBudgetPct = 110.0

	// QueueWarnDepth / QueueFailDepth bound the webhook and mirror queues,
	// each judged on its own depth.
	QueueWarnDepth = 25
	QueueFailDepth = 100

	// GitHubWarnFraction / GitHubFailFraction are the remaining share of
	// the GitHub API budget.
	GitHubWarnFraction = 0.20
	GitHubFailFraction = 0.05

	// ReconcileWarnAge / ReconcileFailAge bound how stale the reconcile
	// backstop's last cycle may be. It ticks every minute while GitHub
	// inbound is wired, so either bound means the loop has stalled.
	ReconcileWarnAge = 30 * time.Minute
	ReconcileFailAge = time.Hour
	// ReconcileStartupGrace is how long after boot a backstop that has not
	// run yet still reads OK: the first tick lands a minute in, so "never
	// ran" is only a failure once that window has clearly passed.
	ReconcileStartupGrace = 5 * time.Minute

	// SignupCapWarnFraction is the share of a nonzero user cap at which the
	// signup check warns.
	SignupCapWarnFraction = 0.90
)

// State is a check's verdict. The zero value is OK; higher is worse, so the
// overall state is the maximum over the checks.
type State int

const (
	OK State = iota
	Warn
	Fail
)

// String is the lowercase token used in markup (data-state, CSS hooks).
func (s State) String() string {
	switch s {
	case Warn:
		return "warn"
	case Fail:
		return "fail"
	default:
		return "ok"
	}
}

// Word is the uppercase label shown next to a status dot, so state never
// relies on color alone.
func (s State) Word() string {
	switch s {
	case Warn:
		return "WARN"
	case Fail:
		return "FAIL"
	default:
		return "OK"
	}
}

// Check keys, stable identifiers for tests and markup hooks.
const (
	CheckServer    = "server"
	CheckStorage   = "storage"
	CheckGit       = "git"
	CheckQueues    = "queues"
	CheckGitHub    = "github"
	CheckReconcile = "reconcile"
	CheckBilling   = "billing"
	CheckSignups   = "signups"
	// CheckReviewData shows only while a review data setting is wrong
	// (fail), or while branches' catch-ups keep failing (warn).
	CheckReviewData = "review_data"
	// CheckReservedNamespaces shows only while repos or accounts sit in a
	// namespace the server keeps for its own routes (warn).
	CheckReservedNamespaces = "reserved_namespaces"
	// CheckClientIP shows only while a proxy relays the server's traffic
	// and none of it can be trusted (warn).
	CheckClientIP = "client_ip"
)

// Check is one subsystem's verdict.
type Check struct {
	Key    string
	Name   string
	State  State
	Value  string // headline, e.g. "62% disk"
	Detail string // small line under the headline
	// Attention is the banner sentence for a non-OK check; empty when OK.
	Attention string
	// Href/HrefLabel name an in-app destination for the banner action when
	// there is an obvious one (the past-due namespace). Empty otherwise.
	Href      string
	HrefLabel string
}

// Report is the roll-up of one Facts read.
type Report struct {
	Checks  []Check
	Overall State
	// At is when the facts behind the report were read.
	At time.Time
}

// Healthy counts the OK checks.
func (r Report) Healthy() int {
	n := 0
	for _, c := range r.Checks {
		if c.State == OK {
			n++
		}
	}
	return n
}

// Attention returns the non-OK checks, FAIL before WARN and otherwise in
// check order, so the first entry is the one the banner leads with.
func (r Report) Attention() []Check {
	var out []Check
	for _, c := range r.Checks {
		if c.State != OK {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].State > out[j].State })
	return out
}

// Headline is the banner title: "All systems normal", or how many checks
// need a look.
func (r Report) Headline() string {
	n := len(r.Attention())
	switch n {
	case 0:
		return "All systems normal"
	case 1:
		return "1 thing needs a look"
	default:
		return fmt.Sprintf("%d things need a look", n)
	}
}

// Rollup evaluates every check the facts support, as of now.
func Rollup(f Facts, now time.Time) Report {
	checks := []Check{serverCheck(f.Process)}
	if s := f.Status; s != nil {
		checks = append(checks, storageCheck(s), gitCheck(s), queuesCheck(s), githubCheck(s))
		if s.ReconcileEnabled {
			checks = append(checks, reconcileCheck(s, f.Process.Uptime, now))
		}
		switch {
		case s.ReviewDataConfigError != "":
			checks = append(checks, reviewDataCheck(s))
		case s.ReviewCatchupFailing > 0:
			checks = append(checks, reviewCatchupCheck(s))
		}
		if len(s.ReservedNamespaces) > 0 {
			checks = append(checks, reservedNamespacesCheck(s))
		}
		if s.ProxyMisconfigured != "" {
			checks = append(checks, Check{Key: CheckClientIP, Name: "Client IP", State: Warn, Value: "Proxy not trusted",
				Detail: "client IPs are the proxy's", Attention: s.ProxyMisconfigured, Href: "/admin/server#client-ip", HrefLabel: "Client IP"})
		}
	}
	if f.Billing != nil {
		checks = append(checks, billingCheck(f.Billing, now))
	}
	if f.Signup != nil {
		users := f.Signup.Users
		if users < 0 && f.Status != nil {
			// The gate's cached counter is unwired (tests, partial setups);
			// the status report counted users the slow way.
			users = int64(f.Status.Users)
		}
		checks = append(checks, signupsCheck(f.Signup, users))
	}
	rep := Report{Checks: checks, At: now}
	for _, c := range checks {
		rep.Overall = max(rep.Overall, c.State)
	}
	return rep
}

// serverCheck is always OK: if the process can render it, it is serving.
func serverCheck(p Process) Check {
	return Check{
		Key:    CheckServer,
		Name:   "Server",
		State:  OK,
		Value:  "up " + FormatUptime(p.Uptime),
		Detail: fmt.Sprintf("rev %s, %d goroutines", p.Revision, p.Goroutines),
	}
}

func storageCheck(s *Status) Check {
	free := FormatBytes(s.DiskFreeBytes)
	c := Check{
		Key:    CheckStorage,
		Name:   "Storage",
		Value:  free + " free",
		Detail: "writable",
	}
	if s.DiskReadOnly {
		c.Detail = "read-only"
	}
	known := s.DiskTotalBytes > 0
	if !known {
		c.Value = "disk unread"
	}
	floor := s.diskFailFloor()
	room := s.cacheRoom()
	switch {
	case s.DiskReadOnly:
		c.State = Fail
		c.Attention = "Storage is read-only with " + free + " free. Pushes, landing and imports are refused until disk space frees up."
	case known && s.DiskFreeBytes < floor:
		c.State = Fail
		c.Attention = fmt.Sprintf("The cache disk has %s free. Writes stop once free space drops below the low-water mark.", free)
	case known && room > 0 && s.DiskFreeBytes < room+floor:
		c.State = Warn
		c.Attention = fmt.Sprintf("The cache disk has %s free, less than the %s the repo caches may still grow into before eviction starts.", free, FormatBytes(room))
	}
	if pct, ok := s.CacheUsedPct(); ok && pct >= CacheOverBudgetPct && c.State == OK {
		c.State = Warn
		c.Attention = fmt.Sprintf("The repo caches hold %s, past their %s budget: eviction cannot free caches in use.",
			FormatBytes(uint64(s.CacheBytes)), FormatBytes(uint64(s.CacheBudgetBytes)))
	}
	return c
}

// diskFailFloor is the free space the storage check FAILs under: twice
// the low-water mark, or DiskFailFloorBytes with the guard off.
func (s *Status) diskFailFloor() uint64 {
	if s.DiskMinFreeBytes > 0 {
		return 2 * uint64(s.DiskMinFreeBytes)
	}
	return DiskFailFloorBytes
}

// cacheRoom is what the repo caches may still grow into before the core
// starts evicting, 0 when they are at or past their budget or the core
// has not reported one.
func (s *Status) cacheRoom() uint64 {
	if s.CacheBudgetBytes <= 0 || s.CacheBytes >= s.CacheBudgetBytes {
		return 0
	}
	return uint64(s.CacheBudgetBytes - max(s.CacheBytes, 0))
}

// CacheUsedPct is the repo caches' share of their budget, and whether the
// core has reported one.
func (s *Status) CacheUsedPct() (float64, bool) {
	if s == nil || s.CacheBudgetBytes <= 0 {
		return 0, false
	}
	return 100 * float64(s.CacheBytes) / float64(s.CacheBudgetBytes), true
}

// reviewDataCheck fails while a review data setting the server cannot use
// refuses review data on every repo. That setting is always
// GITSTACK_DATABASE_URL (config.AppDBConfig), set wherever the operator
// runs the server.
func reviewDataCheck(s *Status) Check {
	return Check{
		Key:       CheckReviewData,
		Name:      "Review data",
		State:     Fail,
		Value:     "Refused",
		Detail:    s.ReviewDataConfigError,
		Attention: "Review data is refused on every repo: " + s.ReviewDataConfigError + ". Fix GITSTACK_DATABASE_URL where the server's environment is set, then restart the server.",
	}
}

// reviewCatchupCheck warns while branches' pushes are refused because
// their review records cannot be caught up to their manifest.
func reviewCatchupCheck(s *Status) Check {
	n := s.ReviewCatchupFailing
	branches := fmt.Sprintf("%d branches need", n)
	if n == 1 {
		branches = "1 branch needs"
	}
	return Check{
		Key:       CheckReviewData,
		Name:      "Review data",
		State:     Warn,
		Value:     fmt.Sprintf("%d failing", n),
		Detail:    "catch-up failed 3 times in a row",
		Attention: branches + " gsadmin reviews skip-push: their review records could not be caught up to their manifest, so their pushes are refused.",
	}
}

// reservedNamespacesCheck warns while repos or accounts from before a
// namespace was reserved for the server's own routes still hold it: they
// are not served on the web or over git until renamed.
func reservedNamespacesCheck(s *Status) Check {
	n := len(s.ReservedNamespaces)
	value := fmt.Sprintf("%d names", n)
	if n == 1 {
		value = "1 name"
	}
	return Check{
		Key:    CheckReservedNamespaces,
		Name:   "Reserved names",
		State:  Warn,
		Value:  value,
		Detail: "web pages and git URLs answer 404",
		Attention: "These repos and accounts use a name the server keeps for its own pages, so their web pages and git URLs answer 404 until renamed: " +
			strings.Join(s.ReservedNamespaces, ", ") + ".",
	}
}

func gitCheck(s *Status) Check {
	c := Check{
		Key:    CheckGit,
		Name:   "Git processes",
		Value:  fmt.Sprintf("%d active", s.GitActive),
		Detail: fmt.Sprintf("%d queued, %s rejected", s.GitQueued, FormatCount(int64(s.GitRejected))),
	}
	if s.GitQueued > 0 {
		c.State = Warn
		c.Attention = fmt.Sprintf("%d git %s waiting for a free slot.", s.GitQueued,
			plural(int64(s.GitQueued), "process is", "processes are"))
	}
	return c
}

func queuesCheck(s *Status) Check {
	c := Check{
		Key:    CheckQueues,
		Name:   "Queues",
		Value:  fmt.Sprintf("%s pending", FormatCount(int64(s.WebhookQueueDepth+s.MirrorQueueDepth))),
		Detail: fmt.Sprintf("webhook %d, mirror %d", s.WebhookQueueDepth, s.MirrorQueueDepth),
	}
	c.State = max(queueState(s.WebhookQueueDepth), queueState(s.MirrorQueueDepth))
	if c.State == OK {
		return c
	}
	webhook, mirror := s.WebhookQueueDepth >= QueueWarnDepth, s.MirrorQueueDepth >= QueueWarnDepth
	switch {
	case webhook && mirror:
		c.Attention = fmt.Sprintf("The webhook and mirror queues are backing up (webhook %d, mirror %d).", s.WebhookQueueDepth, s.MirrorQueueDepth)
	case webhook:
		c.Attention = fmt.Sprintf("The webhook queue is backing up with %d pending deliveries.", s.WebhookQueueDepth)
	default:
		c.Attention = fmt.Sprintf("The mirror queue is backing up with %d pending pushes.", s.MirrorQueueDepth)
	}
	return c
}

func queueState(depth int) State {
	switch {
	case depth >= QueueFailDepth:
		return Fail
	case depth >= QueueWarnDepth:
		return Warn
	default:
		return OK
	}
}

func githubCheck(s *Status) Check {
	c := Check{Key: CheckGitHub, Name: "GitHub API"}
	if s.GitHubRemaining < 0 || s.GitHubLimit <= 0 {
		c.Value = "unknown"
		c.Detail = "no GitHub response seen yet"
		return c
	}
	limit := FormatCount(int64(s.GitHubLimit))
	c.Value = FormatCount(int64(s.GitHubRemaining)) + " left"
	c.Detail = "of " + limit
	until := ""
	if !s.GitHubReset.IsZero() {
		reset := s.GitHubReset.UTC().Format("15:04 MST")
		c.Detail += ", resets " + reset
		until = " until " + reset
	}
	frac := float64(s.GitHubRemaining) / float64(s.GitHubLimit)
	switch {
	case frac < GitHubFailFraction:
		c.State = Fail
	case frac < GitHubWarnFraction:
		c.State = Warn
	}
	if c.State != OK {
		c.Attention = fmt.Sprintf("The GitHub API budget is low: %s of %s calls left%s.",
			FormatCount(int64(s.GitHubRemaining)), limit, until)
	}
	return c
}

func reconcileCheck(s *Status, uptime time.Duration, now time.Time) Check {
	c := Check{Key: CheckReconcile, Name: "Reconcile"}
	if s.ReconcileLastRun.IsZero() {
		if uptime < ReconcileStartupGrace {
			c.Value = "pending"
			c.Detail = "first run due shortly"
			return c
		}
		c.State = Fail
		c.Value = "never"
		c.Detail = "no run since start"
		c.Attention = "The reconcile backstop has not run since the server started, so dropped GitHub webhooks are not being caught up."
		return c
	}
	age := now.Sub(s.ReconcileLastRun)
	c.Value = FormatAgo(s.ReconcileLastRun, now)
	c.Detail = fmt.Sprintf("%d ms, %d %s", s.ReconcileDuration.Milliseconds(), s.ReconcileErrors,
		plural(int64(s.ReconcileErrors), "error", "errors"))
	switch {
	case age > ReconcileFailAge:
		c.State = Fail
		c.Attention = "The reconcile backstop last ran " + c.Value + ", so dropped GitHub webhooks are not being caught up."
	case age > ReconcileWarnAge:
		c.State = Warn
		c.Attention = "The reconcile backstop last ran " + c.Value + ". It normally runs every minute."
	case s.ReconcileErrors > 0:
		c.State = Warn
		c.Attention = fmt.Sprintf("The last reconcile run hit %d %s. The server log names the failing repos.",
			s.ReconcileErrors, plural(int64(s.ReconcileErrors), "error", "errors"))
	}
	return c
}

func billingCheck(b *Billing, now time.Time) Check {
	c := Check{
		Key:    CheckBilling,
		Name:   "Billing",
		Value:  fmt.Sprintf("%d past due", len(b.PastDue)),
		Detail: fmt.Sprintf("%d paying %s", b.Paying, plural(int64(b.Paying), "namespace", "namespaces")),
	}
	if len(b.PastDue) == 0 {
		return c
	}
	c.State = Warn
	first := b.PastDue[0]
	ends := graceDate(first.GraceEnds, now)
	if len(b.PastDue) == 1 {
		c.Attention = fmt.Sprintf("%s is past due. Its grace period ends %s, then the namespace goes read-only.", first.Namespace, ends)
	} else {
		c.Attention = fmt.Sprintf("%s and %d more are past due. %s's grace period ends %s, then the namespace goes read-only.",
			first.Namespace, len(b.PastDue)-1, first.Namespace, ends)
	}
	c.Href = "/" + first.Namespace
	c.HrefLabel = "Open " + first.Namespace
	return c
}

// graceDate renders a grace deadline compactly ("Oct 2"), adding the year
// only when it differs from now's.
func graceDate(t, now time.Time) string {
	if t.Year() != now.Year() {
		return t.UTC().Format("Jan 2, 2006")
	}
	return t.UTC().Format("Jan 2")
}

func signupsCheck(sg *Signup, users int64) Check {
	c := Check{Key: CheckSignups, Name: "Signups", Value: sg.Mode}
	switch {
	case sg.Cap <= 0:
		c.Detail = "no cap"
		return c
	case users < 0:
		c.Detail = fmt.Sprintf("cap %s", FormatCount(int64(sg.Cap)))
		return c
	}
	c.Detail = fmt.Sprintf("%s of %s cap", FormatCount(users), FormatCount(int64(sg.Cap)))
	if float64(users) < SignupCapWarnFraction*float64(sg.Cap) {
		return c
	}
	c.State = Warn
	if users >= int64(sg.Cap) {
		c.Attention = fmt.Sprintf("Signups are at the user cap (%s of %s accounts), so new signups are refused.",
			FormatCount(users), FormatCount(int64(sg.Cap)))
	} else {
		c.Attention = fmt.Sprintf("Signups are at %s of %s accounts, %.0f%% of the user cap.",
			FormatCount(users), FormatCount(int64(sg.Cap)), 100*float64(users)/float64(sg.Cap))
	}
	return c
}
