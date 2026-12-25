package views

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// The homepage (site_home.templ): its page data, the scripts its terminals
// play, and the geometry of the hero's stack figure. The page's motion is
// ui/static/home.js, the hero's review page is the home-review island
// (ui/widgets/home-review), and its styles are ui/styles/site-home.css.

// HomePageData is the homepage. ui/server fills it once per process: the
// demo reviews are highlighted at startup and the plan limits come from
// the plans package.
type HomePageData struct {
	// Reviews are the four reviews of the demo stack, R1 first. The hero
	// figure, the stack figure and the hero's review page all draw them.
	Reviews []HomeReview
	Pricing HomePricing
	// ReviewSrc is the home-review island's chunk URL, BootstrapSrc the
	// widget bootstrap's; Preloads modulepreloads both and their imports.
	ReviewSrc    string
	BootstrapSrc string
	Preloads     []string
	// Islands mounts the site search, which the bar's search trigger opens.
	Islands SiteIslands
	// Preview is the admin's switch between the homepages; nil for everyone
	// else.
	Preview *HomePreview
}

// HomeReview is one review of the demo stack. It is also the review-page
// island's props, so it marshals to the shape the island reads.
type HomeReview struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Path   string `json:"path"`
	Status string `json:"status"` // "added" or "modified"
	// Adds and Dels are the whole file's totals, as the review page's
	// headers show them; Lines is only the first hunk.
	Adds    int            `json:"adds"`
	Dels    int            `json:"dels"`
	Patch   int            `json:"patch"`
	Comment *HomeComment   `json:"comment,omitempty"`
	Lines   []HomeDiffLine `json:"lines"`
}

// HomeComment is a review's one resolved thread.
type HomeComment struct {
	Where string `json:"where"`
	Body  string `json:"body"`
}

// HomeDiffLine is one line of a demo hunk: Kind is "ctx", "add" or "del";
// Old and New are its line numbers, 0 where the side has none; HTML is the
// line highlighted by the tree-sitter engine (ts-* spans).
type HomeDiffLine struct {
	Kind string `json:"kind"`
	Old  int    `json:"old"`
	New  int    `json:"new"`
	HTML string `json:"html"`
}

// HomePricing carries the member caps the pricing section prints, from
// internal/server/account/plans, so the page cannot drift from what the
// server enforces. Prices and the Enterprise column are copy.
type HomePricing struct {
	FreeMembers, ProMembers string
	// PrivateTrial is the admin's private repo trial switch: on, the
	// comparison and the FAQ say private repos on Free are a 14-day trial.
	PrivateTrial bool
}

// homeAddsTotal and homeDelsTotal sum the demo stack, the size of the one
// big review the stack figure starts from.
func homeAddsTotal(rs []HomeReview) int {
	n := 0
	for _, r := range rs {
		n += r.Adds
	}
	return n
}

func homeDelsTotal(rs []HomeReview) int {
	n := 0
	for _, r := range rs {
		n += r.Dels
	}
	return n
}

// homeThousands formats n with a comma per thousand ("2,041").
func homeThousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// num prints a geometry value the way JS would: no trailing zeros.
func num(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// homeHunk is a demo hunk's header, as the review page prints it for the
// unified layout ("@@ -1,12 +1,19 @@"; a new file's old side is -0,0).
func homeHunk(lines []HomeDiffLine) string {
	olds, news := 0, 0
	for _, l := range lines {
		if l.Kind != "add" {
			olds++
		}
		if l.Kind != "del" {
			news++
		}
	}
	old := "-0,0"
	if olds > 0 {
		old = fmt.Sprintf("-1,%d", olds)
	}
	return fmt.Sprintf("@@ %s +1,%d @@", old, news)
}

// homeLineNum prints a gutter number, "" for none.
func homeLineNum(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// homeFileName and homeFileDir split a demo path for the review rail's file
// row ("store.go", "billing/").
func homeFileName(p string) string {
	return p[strings.LastIndex(p, "/")+1:]
}

func homeFileDir(p string) string {
	return p[:strings.LastIndex(p, "/")+1]
}

// homeReviewSubject is a review title without the stack's shared prefix,
// for the hero figure's labels ("subscription model").
func homeReviewSubject(title string) string {
	return strings.TrimPrefix(title, "billing: ")
}

// homeTermSeg is a run of terminal output in one color: "" plain, "o"
// output, "c" comment, "b" blue, "g" green, "a" amber. A section's styles
// may add classes of their own (the rules section's "nw").
type homeTermSeg struct{ C, T string }

// homeTermLine is one terminal line: Cmd is typed after a "$" prompt, Segs
// print whole, and Pause is the typewriter's delay after the line (ms, 0
// for the default).
type homeTermLine struct {
	Cmd   string
	Segs  []homeTermSeg
	Pause int
}

func homeOut(segs ...homeTermSeg) homeTermLine { return homeTermLine{Segs: segs} }
func seg(c, t string) homeTermSeg              { return homeTermSeg{c, t} }

// homeRulesPolicy is the landing rules section's policy.star, in the
// builtins the server reads (docs/operations/landing-policy.md).
var homeRulesPolicy = []homeTermLine{
	homeOut(seg("b", "def"), seg("", " review(r):")),
	homeOut(seg("", "    reqs = [check("), seg("g", `"build-and-test"`), seg("", "), check("), seg("g", `"lint"`), seg("", ")]")),
	homeOut(seg("", " ")),
	homeOut(seg("c", "    # migrations and auth wait for an owner")),
	homeOut(seg("b", "    if"), seg("", " r.touches("), seg("g", `"migrations/**"`), seg("", ", "), seg("g", `"internal/auth/**"`), seg("", "):")),
	homeOut(seg("b", "        return"), seg("", " reqs + [lgtms(1, by = OWNERS, reason = "), seg("g", `"migrations"`), seg("", ")]")),
	homeOut(seg("", " ")),
	homeOut(seg("c", "    # docs land once the checks pass")),
	homeOut(seg("b", "    if"), seg("", " all([f.path.startswith("), seg("g", `"docs/"`), seg("", ") "), seg("b", "for"), seg("", " f "), seg("b", "in"), seg("", " r.files]):")),
	homeOut(seg("b", "        return"), seg("", " reqs")),
	homeOut(seg("b", "    return"), seg("", " reqs + [lgtms(1)]")),
}

// homeRulesStack is the stack under that policy, as gs stack prints it: a
// review the owner rule holds names its reason, in the column where an
// approved review shows its LGTMs.
var homeRulesStack = []homeTermLine{
	{Cmd: "gs stack"},
	homeOut(seg("b", ">"), seg("", " R3  "), seg("g", "ready "), seg("", "  docs: plans guide")),
	homeOut(seg("", "  R2  "), seg("o", "review"), seg("", "  migrations: plans    "), seg("a nw", "needs an owner's LGTM (migrations)")),
	homeOut(seg("", "  R1  "), seg("g", "ready "), seg("", "  billing: plan model  "), seg("g nw", "LGTM 1")),
	homeOut(seg("", " ")),
	homeOut(seg("c", "# an owner approves R2, then")),
	{Cmd: "gs submit --stack"},
	homeOut(seg("g", "submitted"), seg("", " R1 → main "), seg("o", "7c41e0a")),
	homeOut(seg("g", "submitted"), seg("", " R2 → main "), seg("o", "2be9f13")),
	homeOut(seg("g", "submitted"), seg("", " R3 → main "), seg("o", "90d5c72")),
}

// homeMidScript is the Edit mid-stack terminal. home.js steps the rail
// beside it by how many of these lines have finished.
var homeMidScript = []homeTermLine{
	{Segs: []homeTermSeg{seg("c", `# reviewer on r2: "this isn't constant-time."`)}, Pause: 1100},
	{Cmd: "gs checkout r2", Pause: 900},
	{Cmd: `gs amend -m "use crypto/subtle" --resolves C008`},
	{Segs: []homeTermSeg{seg("o", "  amended r2. r3 rebased.")}, Pause: 1300},
	{Cmd: "gs push"},
	{Segs: []homeTermSeg{seg("o", "  r2 patchset 2 ("), seg("a", "revised"), seg("o", ", slice content changed)")}, Pause: 1400},
	{Segs: []homeTermSeg{seg("o", "  r3 patchset 2 ("), seg("g", "rebased"), seg("o", ", slice content unchanged)")}, Pause: 1400},
	{Cmd: "gs top"},
}

// homeMidNarration is the rail's caption per number of finished lines;
// home.js reads it from the caption's data attribute.
var homeMidNarration = []string{
	"R1 to R3 are approved. You are at the top.",
	"A reviewer leaves a thread on R2.",
	"You check out R2.",
	"You amend R2 with the fix.",
	"The amend rewrites R2. R3 rebases on top of it.",
	"You push. --resolves closes the thread on R2.",
	"R2 changed, so its approval resets.",
	"R3 only moved, so its LGTM stays.",
	"Back at the top. Nothing to re-review in R3.",
}

// homeMidNarrationJSON is homeMidNarration for the caption's data attribute.
func homeMidNarrationJSON() string {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range homeMidNarration {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(s))
	}
	b.WriteByte(']')
	return b.String()
}

var homeSkillScript = []homeTermLine{
	{Cmd: "gs skill install ~/.claude/skills/"},
	homeOut(seg("c", "# writes ~/.claude/skills/gitstack/SKILL.md")),
	homeOut(seg("c", "# that path is where Claude Code looks.")),
	homeOut(seg("c", "# pass another directory for a different agent.")),
}

var homeAsks = []struct{ Q, Cmd string }{
	{`"Split this branch into reviews."`, "gs review create"},
	{`"Respond to the comments on r2."`, "gs review comments r2"},
	{`"Land the stack."`, "gs submit --stack"},
}

// homeReadCols is how many columns of code the problem figure draws for
// the whole branch: one bar of them for the pull request, the same
// columns cut into one segment per review for the stack. Each column is a
// few lines of code shrunk down, like an editor's minimap.
const homeReadCols = 12

// homeReadColLines is how many lines each column draws.
const homeReadColLines = 7

// homeReadBugReview and homeReadBugAt place the bug: late in R3's
// slice, about 60% of the way into the branch, deep in the part of the
// pull request nobody read. homeReadBugLine is its line in that column.
const (
	homeReadBugReview = 2
	homeReadBugAt     = 2
	homeReadBugLine   = 3
)

// homeReadLine is one shrunk line of code: its indent and width, in
// percent of the column.
type homeReadLine struct{ Indent, Width int }

// homeReadSeg is one review's slice of the problem figure: its columns,
// the index of its first column along the whole branch, and the index of
// the bug's column within it, or -1.
type homeReadSeg struct {
	R     HomeReview
	Cols  [][]homeReadLine
	Start int
	Bug   int
}

// homeReadSegs splits homeReadCols across the reviews by their added
// lines, the code from a fixed seed so it looks random but renders the
// same every time.
func homeReadSegs(rs []HomeReview) []homeReadSeg {
	total := homeAddsTotal(rs)
	if total == 0 {
		return nil
	}
	seed := uint32(20261109)
	next := func(n uint32) int {
		seed = seed*1664525 + 1013904223
		return int((seed >> 8) % n)
	}
	segs := make([]homeReadSeg, len(rs))
	used, acc := 0, 0
	for i, r := range rs {
		acc += r.Adds
		n := (acc*homeReadCols+total/2)/total - used
		used += n
		cols := make([][]homeReadLine, n)
		for c := range cols {
			lines := make([]homeReadLine, homeReadColLines)
			indent := 0
			for j := range lines {
				// The first line sits at the left edge; later ones step in
				// or out a level, like a function body.
				switch {
				case j == 0:
				case next(3) == 0 && indent < 2:
					indent++
				case next(3) == 0 && indent > 0:
					indent--
				}
				in := indent * 12
				lines[j] = homeReadLine{Indent: in, Width: 100 - in - next(30)}
			}
			cols[c] = lines
		}
		bug := -1
		if i == homeReadBugReview && homeReadBugAt < n {
			bug = homeReadBugAt
			cols[bug][homeReadBugLine] = homeReadLine{Indent: 12, Width: 76}
		}
		segs[i] = homeReadSeg{R: r, Cols: cols, Start: used - n, Bug: bug}
	}
	return segs
}

// homeReadColStyle is a column's position along the whole branch (--x,
// 0 to 1), which sets how brightly the pull request's row draws it.
func homeReadColStyle(x int) string {
	return fmt.Sprintf("--x: %.3f", float64(x)/homeReadCols)
}

// homeReadLineStyle places one shrunk line in its column.
func homeReadLineStyle(l homeReadLine) string {
	return fmt.Sprintf("margin-left: %d%%; width: %d%%", l.Indent, l.Width)
}

// homeReadSegStyle sizes a review's segment by its column count.
func homeReadSegStyle(sg homeReadSeg) string { return fmt.Sprintf("flex: %d 1 0", len(sg.Cols)) }

// homeParallelScript is the Review in parallel terminal: the stack, then
// the two commands a reviewer agent runs on its one review.
var homeParallelScript = []homeTermLine{
	homeOut(seg("c", "# you, to your coding agent:")),
	homeOut(seg("c", `# "Start one reviewer for each review in this stack."`)),
	{Cmd: "gs stack"},
	homeOut(seg("b", ">"), seg("", " R4  "), seg("o", "wip"), seg("", "  billing: webhook handler")),
	homeOut(seg("", "  R3  "), seg("o", "wip"), seg("", "  billing: POST /api/billing")),
	homeOut(seg("", "  R2  "), seg("o", "wip"), seg("", "  billing: persistence layer")),
	homeOut(seg("", "  R1  "), seg("o", "wip"), seg("", "  billing: subscription model")),
	homeOut(seg("", " ")),
	homeOut(seg("c", "# the reviewer on R2 reads only R2")),
	{Cmd: "gs review diff r2"},
	{Cmd: `gs review comment r2 --file internal/billing/store.go --line 88 -m "rows leak if Scan fails"`},
	homeOut(seg("o", "comment 01M6YY6300250DJC0MJHHSXXF0 on R2")),
}

// homeParallelReviews are the rail rows beside it: what each reviewer
// left on its review.
var homeParallelReviews = []struct{ ID, Title, Found string }{
	{"R4", "billing: webhook handler", ""},
	{"R3", "billing: POST /api/billing", "1 thread"},
	{"R2", "billing: persistence layer", "2 threads"},
	{"R1", "billing: subscription model", ""},
}

// homeNoCloneScript is the Work without a clone terminal: an agent's
// three steps, each command's output from a real run against a sandbox
// server, trimmed to the line that matters (gs repo get also lists the
// files, gs repo commit also prints the commit and the review's URL).
var homeNoCloneScript = []homeTermLine{
	homeOut(seg("c", "# 1. find where Prorate is defined and used")),
	{Cmd: "gs repo refs acme/billing-service Prorate"},
	homeOut(seg("g", "def"), seg("", " internal/billing/proration.go:6: func Prorate(cents int64, ...)")),
	homeOut(seg("", "use internal/billing/invoice.go:6:   return Prorate(diff, ...)")),
	homeOut(seg("", " ")),
	homeOut(seg("c", "# 2. download just that folder")),
	{Cmd: "gs repo get acme/billing-service main internal/billing --into work"},
	homeOut(seg("o", "2 files from acme/billing-service at main (5887913) in work")),
	homeOut(seg("", " ")),
	homeOut(seg("c", "# 3. edit the files, then commit them as a review")),
	{Cmd: `gs repo commit acme/billing-service --from work \`},
	homeOut(seg("", `    --branch rounding -m "round days down" --review`)),
	homeOut(seg("g", "opened R12 patchset 1")),
}

// homeNoCloneWins is the legend beside it: what working with no clone
// buys an agent, each backed by a line of the terminal.
var homeNoCloneWins = []struct{ Win, Body string }{
	{"No checkout per agent", "Run agents side by side without a copy of the repo each."},
	{"Starts in a bare sandbox", "A cloud agent needs gs and GS_TOKEN, not Git or a clone."},
	{"Safe when the branch moves", "A commit is refused if the branch changed since the agent read it."},
}

// homeSyncEvent is one GitHub sync event: From is the side it starts on
// ("gs" or "gh"), and each side shows a tag and a label.
type homeSyncEvent struct{ From, LTag, L, RTag, R string }

var homeSyncEvents = []homeSyncEvent{
	{"gh", "Issue", "#42 flaky login", "Issue", "#42 flaky login"},
	{"gh", "Review", "gh-pr/128 · add retries", "PR", "#128 add retries"},
	{"gs", "Comment", `"needs a test"`, "Comment", `"needs a test" as you`},
	{"gh", "Check", "ci passed", "Check", "ci passed"},
	{"gs", "Merged", "gh-pr/128", "Merged", "#128 add retries"},
	{"gs", "Landed", "R3 fixes #42", "Closed", "#42 flaky login"},
}

// homeSyncTimes are an event's reveal delays (ms): its source card, the
// pulse along the track, and the card it lands on.
type homeSyncTimes struct{ Src, Pulse, Dst int }

func homeSyncDelays(i int) homeSyncTimes {
	t := 400 + i*800
	return homeSyncTimes{Src: t, Pulse: t + 180, Dst: t + 700}
}

// homeSections are the page sections the floating index lists, in page
// order. The closing CTA (#try) is not one: the index hides before it.
var homeSections = []struct{ ID, Title string }{
	{"problem", "The problem"},
	{"midstack", "Edit mid-stack"},
	{"parallel", "Parallel review"},
	{"open", "Open source"},
	{"github", "GitHub sync"},
	{"rules", "Landing rules"},
	{"noclone", "No clone"},
	{"agents", "Agents"},
	{"browse", "Web UI"},
	{"pricing", "Pricing"},
}

// homePriceRows is the pricing comparison: "yes" and "no" draw the
// included / not included marks, anything else prints as is.
func homePriceRows(p HomePricing) []struct {
	Group string
	Rows  [][4]string
} {
	repos := [][4]string{
		{"Members on private repos", p.FreeMembers, p.ProMembers, "Unlimited"},
		{"Members on public repos", "Unlimited", "Unlimited", "Unlimited"},
		{"Repos and storage", "Fair use", "Fair use", "Custom"},
	}
	if p.PrivateTrial {
		repos = append([][4]string{{"Private repos", "14-day trial", "yes", "yes"}}, repos...)
	}
	return []struct {
		Group string
		Rows  [][4]string
	}{
		{"Price", [][4]string{
			{"Per member, monthly", "$0", "$12", "Custom"},
			{"Per member a month, billed annually", "$0", "$10", "Custom"},
		}},
		{"Stacking workflow", [][4]string{
			{"gs CLI: split, fold, reorder, amend mid-stack", "yes", "yes", "yes"},
			{"Worktrees and one-command recovery", "yes", "yes", "yes"},
			{"Review UI: comments, threads, LGTM", "yes", "yes", "yes"},
			{"Live updates over SSE", "yes", "yes", "yes"},
			{"Automerge", "yes", "yes", "yes"},
			{"Re-review requests", "yes", "yes", "yes"},
			{"GitHub issues and PRs mirrored in (read-only)", "yes", "yes", "yes"},
			{"Two-way GitHub sync", "yes", "yes", "yes"},
			{"Post to GitHub as yourself", "yes", "yes", "yes"},
			{"Agent skill install", "yes", "yes", "yes"},
		}},
		{"Repos and limits", repos},
		{"Plan", [][4]string{
			{"Priority support", "no", "no", "yes"},
			{"Custom pricing and invoicing", "no", "no", "yes"},
		}},
	}
}

// heroGeo is the geometry of the hero's stack figure (heroStack in
// site_home.templ). The desktop figure has room for titles beside the
// plates; the phone figure (compact) sits above the headline with small plates and just the id
// and state, in a viewBox that holds only the settled stack, so the
// spread-out plates rise into the hero's top padding.
//
// main is a wider, thinner platform in the logo's proportions (half-width
// w * 23/17, thickness t * 0.6), and the settled plates stand flush on it.
// Labels sit in one column right of main's corner; each plate's leader
// reaches out to it.
type heroGeo struct {
	compact bool
	cx      float64 // plate center x
	w       float64 // plate half-width; the top face is 2w wide and w tall
	t       float64 // plate thickness
	s       float64 // pitch between settled plates
	mainY   float64 // center of main's top face
	view    string
	lead    float64 // leader length
	idGap   float64 // id to state
	// stateGap is state to title (desktop only).
	stateGap float64
}

var (
	heroDesktop = heroGeo{cx: 182, w: 130, t: 16, s: 32, mainY: 372, view: "0 0 580 480", lead: 12, idGap: 24, stateGap: 38}
	// The compact viewBox ends just past the widest label ("landed in
	// order") and starts at main's left corner, so centering the box
	// optically centers the figure.
	heroCompact = heroGeo{compact: true, cx: 50, w: 48, t: 8, s: 16, mainY: 85, view: "-18 0 250 124", lead: 6, idGap: 22}
)

func (g heroGeo) mainW() float64 { return math.Round(g.w * 23 / 17) }
func (g heroGeo) mainT() float64 { return g.t * 0.6 }

// heroFaces are the paths of a plate of half-width w and thickness t whose
// top face is centered at (cx, cy).
type heroFaces struct{ Top, Left, Right string }

func heroPlateFaces(cx, cy, w, t float64) heroFaces {
	y := cy - w/2
	p := func(pts ...float64) string {
		var b strings.Builder
		for i := 0; i < len(pts); i += 2 {
			if i == 0 {
				b.WriteString("M")
			} else {
				b.WriteString(" L")
			}
			b.WriteString(num(pts[i]) + " " + num(pts[i+1]))
		}
		b.WriteString(" Z")
		return b.String()
	}
	return heroFaces{
		Top:   p(cx, y, cx+w, y+w/2, cx, y+w, cx-w, y+w/2),
		Left:  p(cx-w, y+w/2, cx, y+w, cx, y+w+t, cx-w, y+w/2+t),
		Right: p(cx, y+w, cx+w, y+w/2, cx+w, y+w/2+t, cx, y+w+t),
	}
}

// plateY centers plate k (1 = R1) one plate thickness above main, then one
// pitch per level.
func (g heroGeo) plateY(k int) float64 { return g.mainY - g.t - g.s*float64(k-1) }

// labelY puts a plate's label level with the middle of its right side.
func heroLabelY(cy, t float64) float64 { return cy + t/2 + 4 }

// mainLabelY keeps the plates' rhythm, one pitch below R1's label.
func (g heroGeo) mainLabelY() float64 { return heroLabelY(g.plateY(1), g.t) + g.s }

// mainEdgeX is where a label line at y meets main's lower right edge,
// which slopes down to the left from main's right corner.
func (g heroGeo) mainEdgeX(y float64) float64 {
	return g.cx + g.mainW() - 2*(y-g.mainY-g.mainT())
}

// plateLeadX starts R1's leader past main's upper right edge, so it never
// crosses main's top face.
func (g heroGeo) plateLeadX(y float64) float64 {
	return math.Max(g.cx+g.w, g.cx+g.mainW()-2*(g.mainY-y))
}

func (g heroGeo) idX() float64    { return g.cx + g.mainW() + 12 + g.lead }
func (g heroGeo) stateX() float64 { return g.idX() + g.idGap }
func (g heroGeo) titleX() float64 { return g.stateX() + g.stateGap }

// heroLeader runs from a shape's right corner (x) to the label column.
type heroLeader struct{ X1, Y, X2 string }

func (g heroGeo) leader(x, y float64) heroLeader {
	return heroLeader{X1: num(x + 6), Y: num(y - 4), X2: num(g.cx + g.mainW() + 6 + g.lead)}
}

// heroGradID is the plates' gradient id, distinct per figure since both
// render on one page.
func (g heroGeo) gradID() string {
	if g.compact {
		return "hk-top-c"
	}
	return "hk-top"
}

// heroLGTMAt is when review k gets its LGTM, in ms from first paint.
func heroLGTMAt(k int) int { return 1900 + (k-1)*800 }

// homeDelay is a --d animation delay style.
func homeDelay(ms int) string { return fmt.Sprintf("--d: %dms", ms) }

// heroPlate is one plate of the hero figure, ready to draw.
type heroPlate struct {
	ID, Title string
	Style     string // --k (level) and --g (LGTM time) for heroStack.css
	Faces     heroFaces
	Lead      heroLeader
	LabelY    string
}

func (g heroGeo) plates(rs []HomeReview) []heroPlate {
	out := make([]heroPlate, 0, len(rs))
	for i, r := range rs {
		k := i + 1
		cy := g.plateY(k)
		ly := heroLabelY(cy, g.t)
		out = append(out, heroPlate{
			ID:     r.ID,
			Title:  homeReviewSubject(r.Title),
			Style:  fmt.Sprintf("--k: %d; --g: %dms", k, heroLGTMAt(k)),
			Faces:  heroPlateFaces(g.cx, cy, g.w, g.t),
			Lead:   g.leader(g.plateLeadX(ly-4), ly),
			LabelY: num(ly),
		})
	}
	return out
}

// heroBase is main, the platform the plates settle onto, with its label.
type heroBase struct {
	Faces            heroFaces
	Lead             heroLeader
	LabelY, StateX   string
	LandedX, LandedY string
}

func (g heroGeo) base() heroBase {
	by := g.mainLabelY()
	b := heroBase{
		Faces:   heroPlateFaces(g.cx, g.mainY, g.mainW(), g.mainT()),
		Lead:    g.leader(g.mainEdgeX(by-4), by),
		LabelY:  num(by),
		StateX:  num(g.idX() + 40),
		LandedX: num(g.idX() + 40),
		LandedY: num(by),
	}
	// The phone figure has no room beside "main base": "landed in order"
	// goes on the line below.
	if g.compact {
		b.LandedX, b.LandedY = num(g.idX()), num(by+15)
	}
	return b
}

// homeRibbonSegClass is a hero ribbon segment's class in the first frame:
// approved ("ok") or waiting on an LGTM ("need"), ringed when shown. The
// home-review island's segState names the same states.
func homeRibbonSegClass(approved, current bool) string {
	c := "hm-rp-ribseg is-need"
	if approved {
		c = "hm-rp-ribseg is-ok"
	}
	if current {
		c += " is-current"
	}
	return c
}

// homeRibbonSegLabel names a hero ribbon segment: "R2 billing: ..., needs
// an LGTM".
func homeRibbonSegLabel(r HomeReview, approved bool) string {
	if approved {
		return r.ID + " " + r.Title + ", approved"
	}
	return r.ID + " " + r.Title + ", needs an LGTM"
}

// homeReviewIndex is r's place in rs, bottom first.
func homeReviewIndex(rs []HomeReview, r HomeReview) int {
	for i, x := range rs {
		if x.ID == r.ID {
			return i
		}
	}
	return 0
}
