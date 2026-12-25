package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/instancelock"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// fixture writes the production-shaped fixture (fixture_plan.go) into an
// empty repo of the sandbox named by GITSTACK_ENV_FILE, with the server
// stopped, on the volume. The storage core, now the only storage, never
// reads the volume, so it refuses until it writes through the core. It writes one pack's share at a time (--batch), and
// the mage target has the shadow copy the repo after each, so the storage
// holds it in as many packs as production's repo, each upload a pack as
// each push's was there; `mage sandbox up --core` then switches over. Each
// share arrives through one `git fast-import`; its reviews, their
// patchset pins, the manifests and the branches are written as the demo
// seed writes them (gitserver/local's SeedRepo): store.SaveReview,
// store.WritePatchsetPin, socket.RewriteManifestRef and refs.UpdateRef.
// With --gc it instead runs the gc the server's gc job runs (gcjob.go),
// as production's volume was.
func fixture(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	repoName := fs.String("repo", "dev/fixture", "the repo, <ns>/<name>; it must exist and be empty")
	owner := fs.String("owner", "dev", "the user who authored and landed the reviews")
	gc := fs.Bool("gc", false, "only gc the repo on the volume, as the server's gc job does")
	batch := fs.Int("batch", -1, "write this pack's share only, from 0; -1 writes them all")
	count := fs.Bool("count", false, "only print how many packs (batches) the fixture has")
	marks := fs.String("marks", "", "fast-import's marks file, kept from one batch to the next")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *count {
		fmt.Println(gitstackShape.Packs)
		return nil
	}
	rt, err := config.LoadRuntime()
	if err != nil {
		return fmt.Errorf("runtime config: %w", err)
	}
	cfg := rt.Config
	// The fixture is written to the volume, which the storage core never
	// reads: until it writes through the core, it refuses a sandbox whose
	// core can run rather than write a repo the server cannot see.
	if cfg.Storage.ConfigError == "" {
		return errors.New("the sandbox runs the storage core, which never reads the volume the fixture is written to")
	}
	lock, err := instancelock.Acquire(cfg.Storage.CoreFolder())
	if err != nil {
		return fmt.Errorf("%w (stop the server first)", err)
	}
	defer func() { _ = lock.Release() }()
	if cfg.AppDB.ConfigError != "" {
		return errors.New(cfg.AppDB.ConfigError)
	}
	sqlDB, err := db.Open(ctx, cfg.AppDB.DatabaseURL, db.Options{AppName: db.AppNameCLI})
	if err != nil {
		return fmt.Errorf("open the app database: %w", err)
	}
	defer sqlDB.Close()
	ns, name, _ := strings.Cut(*repoName, "/")
	rec, ok := registry.NewPostgresStore(sqlDB).Get(ctx, ns, name)
	if !ok {
		return fmt.Errorf("no repo %s (create it first: gs repo create %s)", *repoName, name)
	}
	repoID := rec.RepoID()
	bare, err := gsrepo.Dir(cfg.RepoRoot, repoID.ID)
	if err != nil {
		return err
	}
	if *gc {
		start := time.Now()
		c := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Config: []string{"-c", "pack.threads=1"}}, "gc", "--quiet")
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("gc: %w\n%s", err, out)
		}
		fmt.Printf("fixture: gc of %s took %s\n", *repoName, time.Since(start).Round(time.Millisecond))
		return describeRepo(ctx, bare)
	}
	if *marks == "" {
		*marks = filepath.Join(cfg.Storage.ScratchFolder(), "fixture-marks")
	}
	if *batch <= 0 {
		if n, err := countRefs(ctx, bare, ""); err != nil || n > 0 {
			return fmt.Errorf("%s is not empty (%d refs, %v); the fixture is written once, into a new repo", *repoName, n, err)
		}
		_ = os.Remove(*marks)
	} else if _, err := os.Stat(*marks); err != nil {
		return fmt.Errorf("batch %d needs the marks of the batches before it: %w", *batch, err)
	}
	u, ok := users.NewPostgresStore(sqlDB).ByHandle(ctx, *owner)
	if !ok {
		return fmt.Errorf("no user %s", *owner)
	}
	if cfg.AppDB.ConfigError != "" {
		return errors.New(cfg.AppDB.ConfigError)
	}
	rdb, err := reviewdb.Open(ctx, cfg.AppDB.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open the review database: %w", err)
	}
	defer rdb.Close()
	conn := reviewdb.Ready(rdb)
	defer store.UseChooser(conn.Choose)()
	defer store.UseRepoAdmin(conn)()

	plan, err := planFixture(gitstackShape)
	if err != nil {
		return err
	}
	if *batch <= 0 {
		commits, reviews, pins, manifests, heads := plan.counts()
		fmt.Printf("fixture: %d commits in %d packs, %d reviews with %d patchsets, %d manifests, %d branches\n",
			commits, plan.shape.Packs, reviews, pins, manifests, heads)
	}
	start := time.Now()
	w := &fxWriter{plan: plan, text: newFixtureText(plan.shape), bare: bare, marks: *marks, only: *batch}
	if err := w.importObjects(ctx); err != nil {
		return err
	}
	if err := w.writeReviews(ctx, store.Repo{ID: repoID.ID, Bare: bare}, repoID.String(), u.ULID); err != nil {
		return err
	}
	if *batch < 0 || *batch == plan.shape.Packs-1 {
		_ = os.Remove(*marks)
		fmt.Printf("fixture: written in %s\n", time.Since(start).Round(time.Millisecond))
		return describeRepo(ctx, bare)
	}
	fmt.Printf("fixture: pack %d of %d written in %s\n", *batch+1, plan.shape.Packs, time.Since(start).Round(time.Millisecond))
	return nil
}

// fxWriter writes a plan: the objects through fast-import, then the
// reviews and refs. Marks name commits until fast-import says their ids.
type fxWriter struct {
	plan  *fixturePlan
	text  *fxText
	bare  string
	marks string // fast-import's marks file, kept across its runs
	// only is the one batch (pack) this run writes; -1 writes them all.
	// The batches before it are generated again and thrown away, so the
	// contents and the marks come out as they did.
	only int
	// batch is the batch each review was written in.
	batch []int

	cur      int // the batch being generated
	next     int // the next mark
	mainMark int
	assetVer []int
	// per review: each patchset's tip and base mark, and its squash
	// commit's mark (0 for an open review).
	tips, bases [][]int
	squash      []int
	sha         map[int]string
	tree        map[string]string
}

// sideRef is where fast-import leaves the review commits, which are
// reached by their pins; it is deleted once they are written.
const sideRef = "refs/fixture/side"

func (w *fxWriter) mark() int { w.next++; return w.next }

// importObjects writes every commit, in plan.shape.Packs runs of
// fast-import, so the repo has as many packs: the history splits by
// main's commits.
func (w *fxWriter) importObjects(ctx context.Context) error {
	p := w.plan
	w.assetVer = make([]int, p.shape.Assets)
	w.tips = make([][]int, len(p.reviews))
	w.bases = make([][]int, len(p.reviews))
	w.squash = make([]int, len(p.reviews))
	w.batch = make([]int, len(p.reviews))
	for ri := range w.batch {
		w.batch[ri] = -1 // not generated yet
	}
	steps := 1 + len(p.plain) + p.shape.LandedReviews
	batchOf := func(step int) int { return step * p.shape.Packs / steps }

	var steps2 []func(*bufio.Writer)
	steps2 = append(steps2, w.root)
	for i := range p.plain {
		steps2 = append(steps2, func(b *bufio.Writer) { w.plainCommit(b, i) })
	}
	var open []int
	for si, st := range p.stacks {
		if !st.landed {
			open = append(open, si)
			continue
		}
		for _, ri := range st.reviews {
			steps2 = append(steps2, func(b *bufio.Writer) { w.review(b, ri, true) })
		}
	}
	// The open stacks go in the last pack, off main's tip; their changes
	// do not stay in main's contents.
	last := steps2[len(steps2)-1]
	steps2[len(steps2)-1] = func(b *bufio.Writer) {
		last(b)
		for _, si := range open {
			saved := map[int][]string{}
			for _, ri := range p.stacks[si].reviews {
				for _, f := range p.reviews[ri].files {
					if _, ok := saved[f]; !ok {
						saved[f] = w.text.lines[f]
					}
				}
				w.review(b, ri, false)
			}
			for f, lines := range saved {
				w.text.lines[f] = lines
			}
		}
	}
	for batch := 0; batch < p.shape.Packs; batch++ {
		if w.only >= 0 && batch > w.only {
			break
		}
		w.cur = batch
		var fns []func(*bufio.Writer)
		for s, fn := range steps2 {
			if batchOf(s) == batch {
				fns = append(fns, fn)
			}
		}
		if w.only >= 0 && batch < w.only {
			b := bufio.NewWriter(io.Discard)
			for _, fn := range fns {
				fn(b)
			}
			continue
		}
		if err := w.fastImport(ctx, fns); err != nil {
			return fmt.Errorf("fast-import, pack %d: %w", batch+1, err)
		}
	}
	if err := w.readMarks(); err != nil {
		return err
	}
	if n, err := countRefs(ctx, w.bare, sideRef); err != nil || n == 0 {
		return err
	}
	return refs.DeleteRef(ctx, w.bare, sideRef)
}

// fastImport runs one fast-import over fns' commands: one pack.
func (w *fxWriter) fastImport(ctx context.Context, fns []func(*bufio.Writer)) error {
	c := gitcmd.Command(ctx, gitcmd.Options{GitDir: w.bare}, "fast-import", "--quiet", "--force", "--done",
		"--import-marks-if-exists="+w.marks, "--export-marks="+w.marks)
	stdin, err := c.StdinPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return err
	}
	b := bufio.NewWriterSize(stdin, 1<<20)
	for _, fn := range fns {
		fn(b)
	}
	_, _ = b.WriteString("done\n")
	ferr := b.Flush()
	_ = stdin.Close()
	if err := c.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return ferr
}

func data(b *bufio.Writer, body []byte) {
	fmt.Fprintf(b, "data %d\n", len(body))
	_, _ = b.Write(body)
	_ = b.WriteByte('\n')
}

// commitHeader starts a commit on ref at time at, from the commit marked
// from (0: a root commit).
func commitHeader(b *bufio.Writer, ref string, mark int, at time.Time, msg string, from int) {
	fmt.Fprintf(b, "commit %s\nmark :%d\n", ref, mark)
	fmt.Fprintf(b, "author dev <dev@sandbox> %d +0000\ncommitter dev <dev@sandbox> %d +0000\n", at.Unix(), at.Unix())
	data(b, []byte(msg))
	if from > 0 {
		fmt.Fprintf(b, "from :%d\n", from)
	}
}

func (w *fxWriter) modify(b *bufio.Writer, f int, lines []string) {
	fmt.Fprintf(b, "M 100644 inline %s\n", w.text.paths[f])
	data(b, w.text.body(lines))
}

// assetBlob writes asset a's next version as a blob and returns its mark.
func (w *fxWriter) assetBlob(b *bufio.Writer, a int) int {
	w.assetVer[a]++
	m := w.mark()
	fmt.Fprintf(b, "blob\nmark :%d\n", m)
	data(b, w.plan.assetBytes(a, w.assetVer[a]))
	return m
}

func (w *fxWriter) root(b *bufio.Writer) {
	p := w.plan
	assets := make([]int, p.shape.Assets)
	for a := range assets {
		m := w.mark()
		fmt.Fprintf(b, "blob\nmark :%d\n", m)
		data(b, p.assetBytes(a, 0))
		assets[a] = m
	}
	w.mainMark = w.mark()
	commitHeader(b, "refs/heads/main", w.mainMark, p.start, "fixture: first commit\n", 0)
	for f := range w.text.paths {
		w.modify(b, f, w.text.lines[f])
	}
	for a, m := range assets {
		fmt.Fprintf(b, "M 100644 :%d %s\n", m, assetPath(a))
	}
}

func (w *fxWriter) plainCommit(b *bufio.Writer, i int) {
	c := w.plan.plain[i]
	asset := 0
	if c.asset >= 0 {
		asset = w.assetBlob(b, c.asset)
	}
	m := w.mark()
	commitHeader(b, "refs/heads/main", m, c.at, fmt.Sprintf("fixture: change %d\n", i+1), w.mainMark)
	for _, f := range c.files {
		lines := w.text.changed(f, 1<<40+uint64(i), uint64(f))
		w.modify(b, f, lines)
		w.text.lines[f] = lines
	}
	if asset > 0 {
		fmt.Fprintf(b, "M 100644 :%d %s\n", asset, assetPath(c.asset))
	}
	w.mainMark = m
}

// review writes review ri's patchsets, each a commit over the review
// below it (main for the bottom one), and for a landed review its squash
// commit on main. The last patchset's contents are the review's, and
// main's from then on.
func (w *fxWriter) review(b *bufio.Writer, ri int, landed bool) {
	p := w.plan
	r := p.reviews[ri]
	base := w.mainMark
	if r.pos > 1 {
		below := p.stacks[r.stack].reviews[r.pos-2]
		base = w.tips[below][len(w.tips[below])-1]
	}
	asset := 0
	if r.asset >= 0 {
		asset = w.assetBlob(b, r.asset)
	}
	final := map[int][]string{}
	for v := 1; v <= r.patchsets; v++ {
		m := w.mark()
		at := r.at.Add(time.Duration(v-1) * 7 * time.Minute)
		commitHeader(b, sideRef, m, at, r.title+"\n", base)
		for _, f := range r.files {
			lines := w.text.changed(f, uint64(ri)<<8|uint64(v), uint64(f))
			if v == r.patchsets {
				final[f] = lines
			}
			w.modify(b, f, lines)
		}
		if asset > 0 {
			fmt.Fprintf(b, "M 100644 :%d %s\n", asset, assetPath(r.asset))
		}
		w.tips[ri] = append(w.tips[ri], m)
		w.bases[ri] = append(w.bases[ri], base)
	}
	w.batch[ri] = w.cur
	for f, lines := range final {
		w.text.lines[f] = lines
	}
	if !landed {
		return
	}
	m := w.mark()
	at := r.at.Add(time.Duration(r.patchsets) * 7 * time.Minute)
	commitHeader(b, "refs/heads/main", m, at, r.title+"\n", w.mainMark)
	for _, f := range r.files {
		w.modify(b, f, final[f])
	}
	if asset > 0 {
		fmt.Fprintf(b, "M 100644 :%d %s\n", asset, assetPath(r.asset))
	}
	w.squash[ri] = m
	w.mainMark = m
}

// readMarks reads the commit ids fast-import assigned, and the trees of
// the patchset tips.
func (w *fxWriter) readMarks() error {
	b, err := os.ReadFile(w.marks)
	if err != nil {
		return err
	}
	w.sha = map[int]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		m, sha, ok := strings.Cut(l, " ")
		n, err := strconv.Atoi(strings.TrimPrefix(m, ":"))
		if !ok || err != nil {
			return fmt.Errorf("marks: bad line %q", l)
		}
		w.sha[n] = sha
	}
	var in bytes.Buffer
	for ri, tips := range w.tips {
		if !w.writes(ri) {
			continue
		}
		for _, m := range tips {
			fmt.Fprintln(&in, w.sha[m])
		}
	}
	if in.Len() == 0 {
		return nil
	}
	c := gitcmd.Command(context.Background(), gitcmd.Options{GitDir: w.bare}, "log", "--no-walk=unsorted", "--stdin", "--format=%H %T")
	c.Stdin = &in
	out, err := c.Output()
	if err != nil {
		return fmt.Errorf("read the patchset trees: %w", err)
	}
	w.tree = map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if c, t, ok := strings.Cut(l, " "); ok {
			w.tree[c] = t
		}
	}
	return nil
}

// writes reports whether this run writes review ri's records and pins.
func (w *fxWriter) writes(ri int) bool {
	return w.batch[ri] >= 0 && (w.only < 0 || w.batch[ri] == w.only)
}

// writeReviews writes this run's reviews with their patchsets, each
// pinned before the record as a push pins it, then the manifests and
// the branches of the stacks whose top review it wrote. Review ids are
// the repo's own counter's, R1 up in plan order, so a run knows the ids
// of the reviews an earlier batch wrote.
func (w *fxWriter) writeReviews(ctx context.Context, repo store.Repo, repoName, author string) error {
	h, err := store.Open(ctx, repo)
	if err != nil {
		return err
	}
	defer h.Close()
	p := w.plan
	ids := make([]string, len(p.reviews))
	for ri, r := range p.reviews {
		ids[ri] = fmt.Sprintf("R%d", ri+1)
		if !w.writes(ri) {
			continue
		}
		st := p.stacks[r.stack]
		id, err := store.AllocateReviewID(ctx, h)
		if err != nil {
			return err
		}
		if id != ri+1 {
			return fmt.Errorf("the repo's review counter gave R%d for the fixture's R%d; start over in a new repo", id, ri+1)
		}
		rec := &store.Review{
			ReviewID:         ids[ri],
			Repo:             repoName,
			BranchName:       st.branch,
			BaseBranch:       "main",
			PositionInStack:  r.pos,
			AuthorULID:       author,
			Title:            r.title,
			Status:           store.StatusOpen,
			CreatedAt:        r.at.Format(time.RFC3339),
			DefaultMergeKind: store.MergeKindSquash,
		}
		for v, m := range w.tips[ri] {
			kind := store.PatchsetKindForcePush
			if v == 0 {
				kind = store.PatchsetKindInitial
			}
			tip := w.sha[m]
			if err := store.WritePatchsetPin(ctx, repo.Bare, ids[ri], v+1, tip); err != nil {
				return fmt.Errorf("pin %s/%d: %w", ids[ri], v+1, err)
			}
			rec.Patchsets = append(rec.Patchsets, store.Patchset{
				Num: v + 1, Kind: kind, TipSHA: tip, TipTreeSHA: w.tree[tip], BaseSHA: w.sha[w.bases[ri][v]],
				CommitSHAs: []string{tip}, BranchPushID: fmt.Sprintf("fixture-%s-%d", ids[ri], v+1),
				CreatedAt:    r.at.Add(time.Duration(v) * 7 * time.Minute).Format(time.RFC3339),
				PushedByULID: author,
			})
		}
		if st.landed {
			rec.Status = store.StatusLanded
			rec.LandedAt = r.at.Add(time.Duration(r.patchsets) * 7 * time.Minute).Format(time.RFC3339)
			rec.LandedMergeKind = store.MergeKindSquash
			rec.LandedCommitSHA = w.sha[w.squash[ri]]
			rec.LandedByULID = author
			rec.LandID = fmt.Sprintf("fixture-land-%d", r.stack)
		}
		if _, err := store.SaveReview(ctx, h, rec, ""); err != nil {
			return fmt.Errorf("save %s: %w", ids[ri], err)
		}
		if (ri+1)%500 == 0 {
			fmt.Printf("fixture: R%d of R%d written\n", ri+1, len(p.reviews))
		}
	}
	for _, st := range p.stacks {
		if !st.manifest || !w.writes(st.reviews[len(st.reviews)-1]) {
			continue
		}
		rows := make([]manifest.ManifestRow, len(st.reviews))
		tip := ""
		for i, ri := range st.reviews {
			tips := w.tips[ri]
			tip = w.sha[tips[len(tips)-1]]
			rows[i] = manifest.ManifestRow{ReviewID: ids[ri], TipSHA: tip}
		}
		blob, err := manifest.MarshalBlob(&manifest.Manifest{Branch: st.branch, BranchTip: tip, Reviews: rows})
		if err != nil {
			return err
		}
		blobSHA, err := refs.HashObject(ctx, repo.Bare, blob)
		if err != nil {
			return err
		}
		if err := socket.RewriteManifestRef(ctx, h, repo.Bare, st.branch, blobSHA, ""); err != nil {
			return fmt.Errorf("manifest of %s: %w", st.branch, err)
		}
		if st.head {
			if err := refs.UpdateRef(ctx, repo.Bare, "refs/heads/"+st.branch, tip, ""); err != nil {
				return fmt.Errorf("branch %s: %w", st.branch, err)
			}
		}
	}
	return nil
}

// countRefs counts the repo's refs under prefix ("" for all).
func countRefs(ctx context.Context, bare, prefix string) (int, error) {
	args := []string{"for-each-ref", "--format=%(objectname)"}
	if prefix != "" {
		args = append(args, prefix)
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
	if err != nil {
		return 0, err
	}
	return bytes.Count(out, []byte("\n")), nil
}

// describeRepo prints the repo's refs, distinct ref targets and packs.
func describeRepo(ctx context.Context, bare string) error {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "for-each-ref", "--format=%(objectname) %(refname)").Output()
	if err != nil {
		return err
	}
	targets := map[string]bool{}
	byPrefix := map[string]int{}
	n := 0
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		sha, name, _ := strings.Cut(l, " ")
		targets[sha] = true
		n++
		switch {
		case strings.HasPrefix(name, "refs/gitstack/reviews/"):
			byPrefix["patchset pins"]++
		case strings.HasPrefix(name, "refs/gitstack/branches/"):
			byPrefix["manifests"]++
		case strings.HasPrefix(name, "refs/heads/"):
			byPrefix["branches"]++
		default:
			byPrefix["other"]++
		}
	}
	packs, bytes, err := packFiles(filepath.Join(bare, "objects", "pack"))
	if err != nil {
		return err
	}
	fmt.Printf("fixture: %d refs (%d patchset pins, %d manifests, %d branches, %d other), %d distinct targets; %d packs, %.1f MB\n",
		n, byPrefix["patchset pins"], byPrefix["manifests"], byPrefix["branches"], byPrefix["other"], len(targets), packs, float64(bytes)/1e6)
	return nil
}

func packFiles(dir string) (packs int, size int64, err error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".pack") && !strings.HasSuffix(e.Name(), ".idx") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return 0, 0, err
		}
		if strings.HasSuffix(e.Name(), ".pack") {
			packs++
		}
		size += info.Size()
	}
	return packs, size, nil
}
