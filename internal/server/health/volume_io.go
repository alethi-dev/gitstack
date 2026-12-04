package health

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Volume I/O sources, reported as volume_io_source so a reader of the
// server_health series knows which counters the IOPS figures came from.
const (
	// IOSourceNone means the data volume's device could not be read: macOS
	// dev, or a filesystem with no backing block device (overlayfs, tmpfs).
	IOSourceNone = "none"
	// IOSourceDiskstats is the device's line in /proc/diskstats. Preferred:
	// a Railway volume is its own filesystem on its own device, so the
	// device counters see every operation against it, including journal
	// and writeback I/O the kernel issues outside this process's cgroup.
	IOSourceDiskstats = "diskstats"
	// IOSourceCgroup is the device's line in this process's cgroup v2
	// io.stat, the fallback when /proc/diskstats does not list the device
	// (a virtualized /proc). cgroup v2 io.stat keys by whole disk, so a
	// volume on a partition never matches here and the source falls to none.
	// Mapping the partition to its parent disk would count the other
	// partitions' I/O too, so it is left unmatched.
	IOSourceCgroup = "cgroup"
)

// VolumeIO is a cumulative count of block I/O operations completed against
// the device backing the data volume. Railway caps every volume at 3,000 read
// and 3,000 write IOPS regardless of size, and git is IOPS-heavy, so this is
// the first scale-out trigger (docs/design/2026-09-30-scale-out.md). The
// counts are cumulative since the device appeared, not since process start.
type VolumeIO struct {
	ReadOps  uint64
	WriteOps uint64
	Source   string
}

// ReadVolumeIO returns the I/O operation counts for the block device backing
// path. It never fails: an unreadable device yields Source IOSourceNone, and
// the emitter reports the IOPS figures as -1.
func ReadVolumeIO(path string) VolumeIO {
	major, minor, ok := blockDevice(path)
	if !ok {
		return VolumeIO{Source: IOSourceNone}
	}
	return readVolumeIO("/proc", "/sys/fs/cgroup", major, minor)
}

// readVolumeIO reads the counters for device major:minor under the given proc
// and cgroup2 mount points, which tests point at fixture trees.
func readVolumeIO(procDir, cgroupDir string, major, minor uint32) VolumeIO {
	if b, err := os.ReadFile(filepath.Join(procDir, "diskstats")); err == nil {
		if r, w, ok := parseDiskstats(b, major, minor); ok {
			return VolumeIO{ReadOps: r, WriteOps: w, Source: IOSourceDiskstats}
		}
	}
	for _, p := range ioStatPaths(procDir, cgroupDir) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if r, w, ok := parseIOStat(b, major, minor); ok {
			return VolumeIO{ReadOps: r, WriteOps: w, Source: IOSourceCgroup}
		}
	}
	return VolumeIO{Source: IOSourceNone}
}

// ioStatPaths lists where this process's cgroup v2 io.stat may live. With a
// cgroup namespace (the container default) /proc/self/cgroup reads "0::/" and
// the mount root is the container's own cgroup; without one, the cgroup path
// is relative to the host's root mounted at cgroupDir.
func ioStatPaths(procDir, cgroupDir string) []string {
	var paths []string
	if b, err := os.ReadFile(filepath.Join(procDir, "self", "cgroup")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if rel, ok := strings.CutPrefix(line, "0::"); ok && rel != "/" && rel != "" {
				paths = append(paths, filepath.Join(cgroupDir, rel, "io.stat"))
			}
		}
	}
	return append(paths, filepath.Join(cgroupDir, "io.stat"))
}

// parseDiskstats finds device major:minor in /proc/diskstats and returns its
// reads completed and writes completed (fields 4 and 8). Merged requests count
// once, which is what the device and its IOPS cap see.
func parseDiskstats(b []byte, major, minor uint32) (reads, writes uint64, ok bool) {
	maj, mnr := strconv.FormatUint(uint64(major), 10), strconv.FormatUint(uint64(minor), 10)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 14 || f[0] != maj || f[1] != mnr {
			continue
		}
		r, rerr := strconv.ParseUint(f[3], 10, 64)
		w, werr := strconv.ParseUint(f[7], 10, 64)
		if rerr != nil || werr != nil {
			return 0, 0, false
		}
		return r, w, true
	}
	return 0, 0, false
}

// parseIOStat finds device major:minor in a cgroup v2 io.stat and returns its
// rios and wios counts.
func parseIOStat(b []byte, major, minor uint32) (reads, writes uint64, ok bool) {
	key := strconv.FormatUint(uint64(major), 10) + ":" + strconv.FormatUint(uint64(minor), 10)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || f[0] != key {
			continue
		}
		var haveR, haveW bool
		for _, kv := range f[1:] {
			k, v, _ := strings.Cut(kv, "=")
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				continue
			}
			switch k {
			case "rios":
				reads, haveR = n, true
			case "wios":
				writes, haveW = n, true
			}
		}
		return reads, writes, haveR && haveW
	}
	return 0, 0, false
}
