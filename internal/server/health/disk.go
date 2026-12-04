package health

import "syscall"

// DiskUsage returns the total and available bytes of the filesystem backing
// path. It is used to watch the disk the repo caches are on, where every
// write to a repo runs, so a full disk takes writes down wholesale rather
// than degrading a single subsystem.
func DiskUsage(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize)
	return uint64(st.Blocks) * bsize, uint64(st.Bavail) * bsize, nil
}

// InodeUsage returns the total and free inodes of the filesystem backing
// path. Loose git objects and refs cost an inode each, so an ext4 volume can
// run out of inodes while bytes remain. Both are 0 on a filesystem that does
// not report a fixed inode count.
func InodeUsage(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Files), uint64(st.Ffree), nil
}
