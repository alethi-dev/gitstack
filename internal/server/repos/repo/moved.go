package repo

import "strings"

// MovedPath is path, a request path naming the repo ns/from right after
// prefix (as "<prefix>ns/from", "<prefix>ns/from/..." or
// "<prefix>ns/from.git..."), with from replaced by to: where a request for
// a renamed repo's old name goes. false when path does not name ns/from
// there.
func MovedPath(path, prefix, ns, from, to string) (string, bool) {
	head := prefix + ns + "/" + from
	rest, ok := strings.CutPrefix(path, head)
	if !ok || (rest != "" && !strings.HasPrefix(rest, "/") && !strings.HasPrefix(rest, ".git")) {
		return "", false
	}
	return prefix + ns + "/" + to + rest, true
}
