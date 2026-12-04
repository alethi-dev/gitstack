package health

import "golang.org/x/sys/unix"

// blockDevice returns the major:minor of the device backing path. Major 0 is
// the anonymous-device range (overlayfs, tmpfs, btrfs subvolumes): no block
// device exists whose counters could be read, so it reports not ok.
func blockDevice(path string) (major, minor uint32, ok bool) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, 0, false
	}
	major, minor = unix.Major(st.Dev), unix.Minor(st.Dev)
	return major, minor, major != 0
}
