package gittest

import "golang.org/x/sys/unix"

// cloneTree clones the directory src to dst with one clonefile call: APFS
// shares the blocks copy-on-write, so the cost does not grow with the
// tree's size. It fails off APFS, and copyTree then copies.
func cloneTree(src, dst string) error {
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
}
