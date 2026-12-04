package gitbehavior

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pushSource is a bare repo with main two commits deep and other at the
// first commit.
func pushSource(t *testing.T) (src, c1, c2 string) {
	t.Helper()
	src = newBare(t)
	c1 = commit(t, src, "", map[string]string{"a.txt": "a\n"}, "one")
	c2 = commit(t, src, c1, map[string]string{"b.txt": "b\n"}, "two")
	git(t, src, "update-ref", "refs/heads/main", c2)
	git(t, src, "update-ref", "refs/heads/other", c1)
	return src, c1, c2
}

// The commit step, step 1: by the time receive-pack runs the prepared hook
// it has moved the pushed objects out of quarantine. The hook sees no
// GIT_QUARANTINE_PATH (nor the quarantine's object directory variables),
// every new target is readable from the main object store alone, no
// objects/incoming-* directory is left, and the refs have not moved yet.
// An --atomic push is one transaction; HEAD rides along because it names
// the pushed default branch.
func TestReceivePackLeavesQuarantineBeforePrepared(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	src, c1, c2 := pushSource(t)
	dst := newBare(t)
	h := newHook(t, `
[ "$state" = prepared ] || exit 0
printf '# quarantine=%s objdir=%s alternates=%s\n' "${GIT_QUARANTINE_PATH-unset}" "${GIT_OBJECT_DIRECTORY-unset}" "${GIT_ALTERNATE_OBJECT_DIRECTORIES-unset}" >> "$log"
printf '%s\n' "$lines" | while read old new ref; do
  if env -u GIT_OBJECT_DIRECTORY -u GIT_ALTERNATE_OBJECT_DIRECTORIES -u GIT_QUARANTINE_PATH git --git-dir="$MAINDIR" cat-file -e "$new"; then
    echo "# main store has $ref's target"
  else
    echo "# main store lacks $ref's target"
  fi >> "$log"
done
if ls "$MAINDIR/objects" | grep -q '^incoming-'; then echo '# quarantine dir present'; else echo '# no quarantine dir'; fi >> "$log"
if git --git-dir="$MAINDIR" rev-parse --verify --quiet refs/heads/main >/dev/null; then echo '# main already moved'; else echo '# main not moved yet'; fi >> "$log"
`)
	res := push(t, src, dst, h.receivePack(), "--atomic", dst, "refs/heads/main", "refs/heads/other")
	if res.Code != 0 {
		t.Fatalf("push: exit %d\n%s", res.Code, res.Stderr)
	}
	lines := []string{
		line(zeroOID, c2, "refs/heads/main"),
		line(zeroOID, c1, "refs/heads/other"),
		line(zeroOID, c2, "HEAD"),
	}
	notes := []string{
		"# quarantine=unset objdir=unset alternates=unset",
		"# main store has refs/heads/main's target",
		"# main store has refs/heads/other's target",
		"# main store has HEAD's target",
		"# no quarantine dir",
		"# main not moved yet",
	}
	wantCalls(t, "atomic push", h.calls(t), []call{
		{State: "prepared", Lines: append(append([]string{}, lines...), notes...)},
		{State: "committed", Lines: lines},
	})
}

// A push, step 4: a push without --atomic runs one ref transaction per ref.
func TestNonAtomicPushIsOneTransactionPerRef(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	src, c1, c2 := pushSource(t)
	dst := newBare(t)
	h := newHook(t, "")
	res := push(t, src, dst, h.receivePack(), dst, "refs/heads/main", "refs/heads/other")
	if res.Code != 0 {
		t.Fatalf("push: exit %d\n%s", res.Code, res.Stderr)
	}
	wantCalls(t, "plain push", h.calls(t), append(
		pair(line(zeroOID, c2, "refs/heads/main"), line(zeroOID, c2, "HEAD")),
		pair(line(zeroOID, c1, "refs/heads/other"))...))
}

// A push, step 3, and the Risks row "a refused hook leaves a push half
// done": a refusing prepared hook kills receive-pack itself (exit 128,
// "ref updates aborted by hook"), so the client sees the connection drop,
// not a per-ref rejection. Without --atomic, refs whose transactions
// committed before the refused one stay moved.
func TestRefusingHookKillsReceivePack(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	src, _, c2 := pushSource(t)

	t.Run("atomic", func(t *testing.T) {
		dst := newBare(t)
		h := newHook(t, `[ "$state" = prepared ] && exit 1; exit 0`)
		res := push(t, src, dst, h.receivePack(), "--atomic", dst, "refs/heads/main", "refs/heads/other")
		wantDropped(t, res)
		if out := git(t, dst, "for-each-ref"); out != "" {
			t.Fatalf("refused atomic push left refs:\n%s", out)
		}
	})

	t.Run("plain", func(t *testing.T) {
		dst := newBare(t)
		h := newHook(t, `
if [ "$state" = prepared ] && printf '%s\n' "$lines" | grep -q ' refs/heads/other$'; then exit 1; fi
exit 0`)
		res := push(t, src, dst, h.receivePack(), dst, "refs/heads/main", "refs/heads/other")
		wantDropped(t, res)
		if got := git(t, dst, "for-each-ref", "--format=%(refname) %(objectname)"); got != "refs/heads/main "+c2 {
			t.Fatalf("refs after a push refused at its second ref:\n%s", got)
		}
	})
}

// A push's receive-pack runs with receive.hideRefs=refs/gitstack/reviews/
// (smartHTTPOpts in gitserver/local), so a push's ref advertisement leaves
// out the patchset pins, most of a busy repo's refs. On git 2.39:
//
//   - advertise: receive-pack's advertisement leaves the pins out, while
//     upload-pack's (fetches, gs sync) still shows them.
//   - dangling: a pin pointing at a missing object still refuses every
//     push, hidden or not, as issue #263 found: receive-pack's
//     connectivity check walks every ref, hidden ones included. So the
//     push advertise keeps looking for dangling pins first
//     (advertiseReceivePackUnderCore). A git whose check skips hidden
//     refs fails this probe, and that scan can then go.
//   - no push into the namespace: receive-pack refuses an update to a
//     hidden ref, so no client can write a pin. Only the server does, with
//     update-ref.
func TestReceivePackHiddenRefs(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	src, c1, _ := pushSource(t)
	const (
		pin      = "refs/gitstack/reviews/R1/patchsets/1"
		dangling = "refs/gitstack/reviews/R2/patchsets/1"
		missing  = "1111111111111111111111111111111111111111"
		hideRefs = "receive.hideRefs=refs/gitstack/reviews/"
	)
	// newDst has main at c1 and a pin at c1, and with broken a pin at an
	// object it lacks. update-ref refuses a missing target, so that pin is
	// written as a loose ref file, as #263's interrupted push left it.
	newDst := func(t *testing.T, broken bool) string {
		t.Helper()
		dst := newBare(t)
		git(t, dst, "fetch", "--quiet", src, "refs/heads/other:refs/heads/main")
		git(t, dst, "update-ref", pin, c1)
		if broken {
			path := filepath.Join(dst, filepath.FromSlash(dangling))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(missing+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dst
	}
	mainAt := func(t *testing.T, dst string) string {
		t.Helper()
		return git(t, dst, "rev-parse", "refs/heads/main")
	}

	t.Run("advertise", func(t *testing.T) {
		dst := newDst(t, false)
		recv := git(t, dst, "-c", hideRefs, "receive-pack", "--advertise-refs", dst)
		if !strings.Contains(recv, "refs/heads/main") || strings.Contains(recv, "refs/gitstack/reviews/") {
			t.Fatalf("receive-pack advertisement:\n%s", recv)
		}
		upload := git(t, dst, "-c", hideRefs, "upload-pack", "--advertise-refs", dst)
		if !strings.Contains(upload, pin) {
			t.Fatalf("upload-pack advertisement lacks %s:\n%s", pin, upload)
		}
	})

	t.Run("dangling", func(t *testing.T) {
		for _, rp := range []string{"git receive-pack", "git -c " + hideRefs + " receive-pack"} {
			dst := newDst(t, true)
			res := push(t, src, dst, rp, dst, "refs/heads/main")
			if res.Code == 0 || !strings.Contains(res.Stdout, "missing necessary objects") ||
				!strings.Contains(res.Stderr, "bad object "+dangling) {
				t.Fatalf("%s: push past a dangling pin: exit %d\nstdout %q\nstderr %q", rp, res.Code, res.Stdout, res.Stderr)
			}
			if got := mainAt(t, dst); got != c1 {
				t.Fatalf("%s: refused push moved main to %s", rp, got)
			}
		}
	})

	t.Run("no push into the namespace", func(t *testing.T) {
		dst := newDst(t, false)
		const target = "refs/gitstack/reviews/R3/patchsets/1"
		res := push(t, src, dst, "git -c "+hideRefs+" receive-pack", dst, "refs/heads/main:"+target)
		if res.Code == 0 || !strings.Contains(res.Stdout, "deny updating a hidden ref") {
			t.Fatalf("push into the hidden namespace: exit %d\nstdout %q\nstderr %q", res.Code, res.Stdout, res.Stderr)
		}
		if refExists(t, dst, target) {
			t.Fatalf("refused push wrote %s", target)
		}
		if got := mainAt(t, dst); got != c1 {
			t.Fatalf("refused push moved main to %s", got)
		}
	})
}

// wantDropped checks a push whose receive-pack died on a hook refusal.
func wantDropped(t *testing.T, res result) {
	t.Helper()
	if res.Code != 128 ||
		!strings.Contains(res.Stderr, "fatal: ref updates aborted by hook") ||
		!strings.Contains(res.Stderr, "the remote end hung up unexpectedly") {
		t.Fatalf("refused push: exit %d, stderr %q", res.Code, res.Stderr)
	}
	if strings.Contains(res.Stdout, "!\t") {
		t.Fatalf("refused push reported a per-ref rejection, want a dropped connection:\n%s", res.Stdout)
	}
}

// The commit step, step 1 lists fetch as a writer: a fetch runs one
// transaction per updated ref, or one for all of them with --atomic, the
// same split as receive-pack.
func TestFetchTransactions(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	src, c1, c2 := pushSource(t)
	dst := newBare(t)
	h := newHook(t, "")
	git(t, dst, h.args("fetch", "--quiet", src, "+refs/heads/*:refs/gitstack/github-incoming/*")...)
	wantCalls(t, "fetch", h.calls(t), append(
		pair(line(zeroOID, c2, "refs/gitstack/github-incoming/main")),
		pair(line(zeroOID, c1, "refs/gitstack/github-incoming/other"))...))

	h.reset(t)
	git(t, dst, h.args("fetch", "--quiet", "--atomic", src, "+refs/heads/*:refs/fetched/*")...)
	wantCalls(t, "fetch --atomic", h.calls(t), pair(
		line(zeroOID, c2, "refs/fetched/main"),
		line(zeroOID, c1, "refs/fetched/other"),
	))
}
