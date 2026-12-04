package reporead

import (
	"fmt"
	"strings"
)

// ParseRevPath splits git's <rev>:<path> form. A rev never holds a colon
// (git refuses one in a ref name), so the first colon splits. A bare rev
// has path "". The path's surrounding slashes are dropped.
func ParseRevPath(arg string) (rev, path string, err error) {
	rev, path, _ = strings.Cut(arg, ":")
	if rev == "" {
		return "", "", fmt.Errorf("%q: name a rev, as in main:%s", arg, strings.Trim(path, "/"))
	}
	return rev, strings.Trim(path, "/"), nil
}

// CheckCompareSpec reports whether spec is <base>...<head> or
// <base>..<head>, the forms GET .../compare takes.
func CheckCompareSpec(spec string) error {
	sep := "..."
	if !strings.Contains(spec, sep) {
		sep = ".."
	}
	base, head, found := strings.Cut(spec, sep)
	if !found || base == "" || head == "" {
		return fmt.Errorf("%q: want <base>...<head> (changes on head since it forked from base) or <base>..<head> (the two tips diffed directly)", spec)
	}
	return nil
}
