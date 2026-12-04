package gshttp

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
)

// A renamed repo's old name redirects to it (the server's 307, which the
// client follows), with the repo's name now in protocol.HeaderRepoMoved.
// gs says so once per command for each repo, with the command that points
// a clone at the new name.

var (
	movedSeen sync.Map // "ns/old" -> struct{}
	// movedOut is where the notice goes; a var for tests.
	movedOut io.Writer = os.Stderr
)

// noteRepoMoved prints, the first time this process hears it, that the repo
// u names under /api/v1/repos/ is now moved ("ns/name").
func noteRepoMoved(u *url.URL, moved string) {
	rest, ok := strings.CutPrefix(u.Path, "/api/v1/repos/")
	if !ok {
		return
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return
	}
	old := parts[0] + "/" + parts[1]
	if old == moved || strings.ContainsAny(moved, " \t\r\n") || strings.Count(moved, "/") != 1 {
		return
	}
	if _, seen := movedSeen.LoadOrStore(old, struct{}{}); seen {
		return
	}
	clone := u.Scheme + "://" + u.Host + "/" + moved + ".git"
	fmt.Fprintf(movedOut, "gs: %s is now %s\n  next: gs remote set-url origin %s\n", old, moved, clone)
}
