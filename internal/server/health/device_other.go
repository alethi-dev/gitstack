//go:build !linux

package health

// blockDevice reports not ok off Linux: /proc/diskstats and cgroup io.stat
// exist only there, so volume I/O is unknown on macOS dev.
func blockDevice(string) (major, minor uint32, ok bool) {
	return 0, 0, false
}
