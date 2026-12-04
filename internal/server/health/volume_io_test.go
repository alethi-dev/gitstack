package health

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// diskstatsFixture is a /proc/diskstats excerpt in the 20-field (5.5+) format:
// a whole disk, its partition, and the volume's device-mapper device, so the
// lookup must match on major:minor and not on position.
const diskstatsFixture = `   8       0 sda 9001 12 4000 100 7000 30 9000 200 0 300 400 0 0 0 0 0 0
   8       1 sda1 8000 10 3000 90 6000 20 8000 180 0 280 370 0 0 0 0 0 0
 253       5 dm-5 123456 0 987654 4321 654321 0 1234567 8765 2 9999 13086 0 0 0 0 0 0
`

// ioStatFixture is a cgroup v2 io.stat excerpt.
const ioStatFixture = `8:0 rbytes=1459200 wbytes=314773504 rios=192 wios=353 dbytes=0 dios=0
253:5 rbytes=90000 wbytes=180000 rios=4100 wios=7200 dbytes=0 dios=0
`

func TestParseDiskstatsPicksDeviceByMajorMinor(t *testing.T) {
	r, w, ok := parseDiskstats([]byte(diskstatsFixture), 253, 5)
	if !ok || r != 123456 || w != 654321 {
		t.Fatalf("parseDiskstats(253:5) = %d, %d, %v; want 123456, 654321, true", r, w, ok)
	}
	// A partition has its own line; it must not read the whole disk's.
	r, w, ok = parseDiskstats([]byte(diskstatsFixture), 8, 1)
	if !ok || r != 8000 || w != 6000 {
		t.Fatalf("parseDiskstats(8:1) = %d, %d, %v; want 8000, 6000, true", r, w, ok)
	}
	if _, _, ok := parseDiskstats([]byte(diskstatsFixture), 253, 0); ok {
		t.Fatalf("parseDiskstats(253:0) found a device that is not listed")
	}
}

func TestParseIOStatPicksDevice(t *testing.T) {
	r, w, ok := parseIOStat([]byte(ioStatFixture), 253, 5)
	if !ok || r != 4100 || w != 7200 {
		t.Fatalf("parseIOStat(253:5) = %d, %d, %v; want 4100, 7200, true", r, w, ok)
	}
	if _, _, ok := parseIOStat([]byte(ioStatFixture), 8, 1); ok {
		t.Fatalf("parseIOStat(8:1) found a device that is not listed")
	}
	// A line missing wios is not a usable reading.
	if _, _, ok := parseIOStat([]byte("253:5 rbytes=1 rios=2\n"), 253, 5); ok {
		t.Fatalf("parseIOStat accepted a line without wios")
	}
}

// writeFile creates dir/rel with body, making parent directories.
func writeFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadVolumeIOSourceOrder(t *testing.T) {
	t.Run("diskstats first", func(t *testing.T) {
		proc, cg := t.TempDir(), t.TempDir()
		writeFile(t, proc, "diskstats", diskstatsFixture)
		writeFile(t, proc, "self/cgroup", "0::/\n")
		writeFile(t, cg, "io.stat", ioStatFixture)
		got := readVolumeIO(proc, cg, 253, 5)
		want := VolumeIO{ReadOps: 123456, WriteOps: 654321, Source: IOSourceDiskstats}
		if got != want {
			t.Fatalf("readVolumeIO = %+v, want %+v", got, want)
		}
	})
	t.Run("cgroup when diskstats lacks the device", func(t *testing.T) {
		proc, cg := t.TempDir(), t.TempDir()
		writeFile(t, proc, "diskstats", "   8       0 sda 1 0 1 1 1 0 1 1 0 1 1 0 0 0 0 0 0\n")
		writeFile(t, proc, "self/cgroup", "0::/\n")
		writeFile(t, cg, "io.stat", ioStatFixture)
		got := readVolumeIO(proc, cg, 253, 5)
		want := VolumeIO{ReadOps: 4100, WriteOps: 7200, Source: IOSourceCgroup}
		if got != want {
			t.Fatalf("readVolumeIO = %+v, want %+v", got, want)
		}
	})
	t.Run("cgroup without a namespace", func(t *testing.T) {
		// No cgroupns: the process's cgroup is a path under the host root,
		// and the root's own io.stat (if any) is the wrong cgroup.
		proc, cg := t.TempDir(), t.TempDir()
		writeFile(t, proc, "self/cgroup", "0::/system.slice/app.scope\n")
		writeFile(t, cg, "system.slice/app.scope/io.stat", ioStatFixture)
		writeFile(t, cg, "io.stat", "253:5 rios=1 wios=1\n")
		got := readVolumeIO(proc, cg, 253, 5)
		want := VolumeIO{ReadOps: 4100, WriteOps: 7200, Source: IOSourceCgroup}
		if got != want {
			t.Fatalf("readVolumeIO = %+v, want %+v", got, want)
		}
	})
	t.Run("none", func(t *testing.T) {
		got := readVolumeIO(t.TempDir(), t.TempDir(), 253, 5)
		if got != (VolumeIO{Source: IOSourceNone}) {
			t.Fatalf("readVolumeIO with no sources = %+v, want Source none", got)
		}
	})
}

func TestVolumeIOPSFromDeltas(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	prev := Snapshot{CollectedAt: t0, VolumeReadOpsTotal: 1000, VolumeWriteOpsTotal: 500, VolumeIOSource: IOSourceDiskstats}
	cur := Snapshot{CollectedAt: t0.Add(60 * time.Second), VolumeReadOpsTotal: 91000, VolumeWriteOpsTotal: 30500, VolumeIOSource: IOSourceDiskstats}
	d := cur.DeltaFrom(prev)
	if d.Seconds != 60 || !d.VolumeIOKnown || d.VolumeReadOps != 90000 || d.VolumeWriteOps != 30000 {
		t.Fatalf("DeltaFrom = %+v; want 60s, known, 90000 reads, 30000 writes", d)
	}
	p := cur.Properties(d)
	for name, want := range map[string]any{
		"volume_io_source":       IOSourceDiskstats,
		"volume_read_ops_total":  uint64(91000),
		"volume_read_ops_delta":  uint64(90000),
		"volume_read_iops":       float64(1500),
		"volume_write_ops_total": uint64(30500),
		"volume_write_ops_delta": uint64(30000),
		"volume_write_iops":      float64(500),
	} {
		if got := p[name]; got != want {
			t.Errorf("Properties[%q] = %v (%T), want %v (%T)", name, got, got, want, want)
		}
	}
}

func TestVolumeIOUnknownReportsMinusOne(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	known := Snapshot{CollectedAt: t0, VolumeReadOpsTotal: 1000, VolumeWriteOpsTotal: 500, VolumeIOSource: IOSourceDiskstats}
	cases := map[string]struct{ prev, cur Snapshot }{
		"unreadable now": {known, Snapshot{CollectedAt: t0.Add(time.Minute), VolumeIOSource: IOSourceNone}},
		"zero value":     {known, Snapshot{CollectedAt: t0.Add(time.Minute)}},
		// Counters from different sources do not subtract.
		"source changed": {known, Snapshot{CollectedAt: t0.Add(time.Minute), VolumeReadOpsTotal: 5000, VolumeWriteOpsTotal: 9000, VolumeIOSource: IOSourceCgroup}},
		// No interval: totals are real but a rate is not.
		"no timestamp": {Snapshot{VolumeReadOpsTotal: 1, VolumeWriteOpsTotal: 1, VolumeIOSource: IOSourceDiskstats}, known},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := tc.cur.Properties(tc.cur.DeltaFrom(tc.prev))
			for _, k := range []string{"volume_read_iops", "volume_write_iops"} {
				if p[k] != -1 && p[k] != float64(-1) {
					t.Errorf("%s = %v, want -1", k, p[k])
				}
			}
		})
	}
	// Unknown now: every volume figure is -1 and the source says none.
	p := cases["unreadable now"].cur.Properties(Delta{})
	if p["volume_io_source"] != IOSourceNone || p["volume_read_ops_total"] != -1 || p["volume_write_ops_delta"] != -1 {
		t.Errorf("unknown volume properties = source %v, read total %v, write delta %v; want none, -1, -1",
			p["volume_io_source"], p["volume_read_ops_total"], p["volume_write_ops_delta"])
	}
}

func TestVolumeIOCounterResetClampsToZero(t *testing.T) {
	// A device re-attached across a restart restarts its counters.
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	prev := Snapshot{CollectedAt: t0, VolumeReadOpsTotal: 9000, VolumeWriteOpsTotal: 9000, VolumeIOSource: IOSourceDiskstats}
	cur := Snapshot{CollectedAt: t0.Add(time.Minute), VolumeReadOpsTotal: 10, VolumeWriteOpsTotal: 20, VolumeIOSource: IOSourceDiskstats}
	p := cur.Properties(cur.DeltaFrom(prev))
	if p["volume_read_iops"] != float64(0) || p["volume_write_iops"] != float64(0) {
		t.Errorf("iops after reset = %v / %v, want 0 / 0", p["volume_read_iops"], p["volume_write_iops"])
	}
}

func TestInodeUsageAndPct(t *testing.T) {
	total, free, err := InodeUsage(os.TempDir())
	if err != nil {
		t.Fatalf("InodeUsage(tmp): %v", err)
	}
	if free > total {
		t.Errorf("free inodes %d > total %d", free, total)
	}
	s := Snapshot{DiskInodesTotal: 1000, DiskInodesFree: 100}
	if got := s.InodesUsedPct(); got != 90 {
		t.Errorf("InodesUsedPct() = %v, want 90", got)
	}
	if got := (Snapshot{}).InodesUsedPct(); got != 0 {
		t.Errorf("InodesUsedPct() with zero total = %v, want 0", got)
	}
	if got := s.Properties(Delta{})["disk_inodes_used_pct"]; got != float64(90) {
		t.Errorf("disk_inodes_used_pct = %v, want 90", got)
	}
	// Used bytes is the 1 TB volume-cap trigger, so it is emitted directly.
	b := Snapshot{DiskTotalBytes: 1000, DiskFreeBytes: 250}.Properties(Delta{})
	if got := b["disk_used_bytes"]; got != uint64(750) {
		t.Errorf("disk_used_bytes = %v, want 750", got)
	}
}
