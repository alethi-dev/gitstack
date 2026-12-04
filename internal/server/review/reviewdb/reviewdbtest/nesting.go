package reviewdbtest

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// An operation opens one handle and passes it to everything it calls;
// nothing inside it opens a second (docs/design/2026-10-20-review-data-in-
// postgres.md, Code shape). A unit of work holds the repo's review_repos
// row lock until it commits, and Apply refuses a unit nested inside
// another on the same handle (ErrInsideApply). A second handle gets past
// that guard: a unit run through it inside the first handle's unit waits
// on the row lock the first holds, a deadlock only the unit's deadline
// (ApplyTimeout) ends. nestingWatch catches that: it counts the handles
// each goroutine holds open, and a handle opened by a goroutine that
// already holds one is a leak.
//
// Handles a test holds itself (opened from a _test.go file or through the
// storetest shims) do not count: a test keeps one open while it calls an
// operation, which is not an operation nesting its own. A borrowed view of
// a lent handle (store.Lend) is not a handle of its own and does not count
// either.
//
// What this does not see:
//   - A production open under a handle only a test holds. A test that
//     hands its own handle to production code (landing.ReconcilePending,
//     say) and that code then opens a second handle nests unseen. Counting
//     the tests' handles would close the gap but fail every test that
//     keeps a fixture handle open while it calls an operation; production
//     code always opens its outer handle itself, which this does count.
//   - Another goroutine's handle. An operation that, inside a unit of
//     work, waits on another goroutine's unit on the same repo deadlocks
//     the same way.

// storePkg and testPkgs name the functions a handle's opener is looked up
// past (the store's own) and those whose handles do not count.
const storePkg = "github.com/alethi-dev/gitstack/internal/server/review/store."

var testPkgs = []string{
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest.",
}

// held is the open, counted handles of each goroutine, by goroutine id:
// for each, where it was opened.
type held struct {
	mu   sync.Mutex
	open map[uint64][]string
}

var holding held

// nestingWatch is the store.HandleWatch Run installs.
func nestingWatch() (closed func()) {
	opener, counted := openedBy()
	if !counted {
		return func() {}
	}
	return watchOpen(goroutineID(), opener)
}

// watchOpen counts a handle goroutine g opened at opener, noting a leak
// when g already holds one, and returns what uncounts it.
func watchOpen(g uint64, opener string) (closed func()) {
	holding.mu.Lock()
	if holding.open == nil {
		holding.open = map[uint64][]string{}
	}
	outer := holding.open[g]
	holding.open[g] = append(outer, opener)
	holding.mu.Unlock()
	if len(outer) > 0 {
		leaks.noteNested(fmt.Sprintf("a review data handle opened at %s while the same goroutine holds one opened at %s", opener, outer[len(outer)-1]))
	}
	return func() {
		holding.mu.Lock()
		defer holding.mu.Unlock()
		list := holding.open[g]
		for i := len(list) - 1; i >= 0; i-- {
			if list[i] == opener {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(holding.open, g)
		} else {
			holding.open[g] = list
		}
	}
}

// openedBy is the first function outside package store on the stack of the
// Open being watched, as "func (file:line)", and whether its handle counts:
// not when a test or a test shim opened it.
func openedBy() (string, bool) {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if strings.HasPrefix(f.Function, storePkg) {
			if !more {
				return "", false
			}
			continue
		}
		if strings.HasSuffix(f.File, "_test.go") {
			return "", false
		}
		for _, p := range testPkgs {
			if strings.HasPrefix(f.Function, p) {
				return "", false
			}
		}
		return fmt.Sprintf("%s (%s:%d)", f.Function, f.File, f.Line), true
	}
}

// goroutineID reads the calling goroutine's id from its stack header
// ("goroutine 42 [running]:").
func goroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) < 2 {
		return 0
	}
	id, _ := strconv.ParseUint(fields[1], 10, 64)
	return id
}

var _ store.HandleWatch = nestingWatch

// Rule 4 of the design's writes (one lock order): the repo lock, then the
// repo's review_repos row lock a unit of work takes. Code that holds a
// handle closes it before it takes the repo lock; otherwise a unit run
// through that handle could wait for the repo lock while it holds the row
// lock, as a writer that holds the repo lock (a land, a push) waits for
// the row lock: a deadlock. The check flags any Acquire while a handle is
// open, not only one inside a unit, since the handle is where the unit
// runs. lockOrderCheck, the
// repolock.OnAcquire check Run installs, notes an Acquire by a goroutine
// that holds a counted handle, and Run fails the package for it as for a
// nested open (the design had the helper panic; noting it fails the run
// even when the breach happens on a handler goroutine that recovers
// panics). Handles a test holds itself do not count, as above.
func lockOrderCheck(bare string) {
	g := goroutineID()
	holding.mu.Lock()
	outer := holding.open[g]
	var opener string
	if len(outer) > 0 {
		opener = outer[len(outer)-1]
	}
	holding.mu.Unlock()
	if opener == "" {
		return
	}
	leaks.noteNested(fmt.Sprintf("the repo lock on %s taken at %s while the same goroutine holds a review data handle opened at %s", bare, acquiredBy(), opener))
}

// repolockPkg names the functions an Acquire's caller is looked up past.
const repolockPkg = "github.com/alethi-dev/gitstack/internal/server/repos/repolock."

// acquiredBy is the first function outside package repolock and the check
// on the stack of the Acquire being checked, as "func (file:line)".
func acquiredBy() string {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, repolockPkg) && !strings.HasSuffix(f.Function, ".lockOrderCheck") && !strings.HasSuffix(f.Function, ".acquiredBy") {
			return fmt.Sprintf("%s (%s:%d)", f.Function, f.File, f.Line)
		}
		if !more {
			return "an unknown caller"
		}
	}
}
