package health

import (
	"os/exec"
	"testing"
	"time"
)

// TestChildCPUCountsReapedChild runs a CPU-bound child and checks its CPU
// lands in ChildCPU once it is reaped.
func TestChildCPUCountsReapedChild(t *testing.T) {
	before, err := ChildCPU()
	if err != nil {
		t.Fatalf("ChildCPU: %v", err)
	}
	burn := exec.Command("sh", "-c", "i=0; while [ $i -lt 100000 ]; do i=$((i+1)); done")
	if err := burn.Run(); err != nil {
		t.Fatalf("burn: %v", err)
	}
	spent := burn.ProcessState.UserTime() + burn.ProcessState.SystemTime()
	if spent < 20*time.Millisecond {
		t.Skipf("child used only %v of CPU; too little to measure", spent)
	}
	after, err := ChildCPU()
	if err != nil {
		t.Fatalf("ChildCPU: %v", err)
	}
	// Other tests' children can only add to the counter, never subtract.
	// Allow 1ms of rounding between the two rusage readings.
	if got := after - before; got < spent-time.Millisecond {
		t.Fatalf("ChildCPU grew by %v, want at least the child's %v", got, spent)
	}
}

func TestGitCPUDeltaAndCores(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	prev := Snapshot{CollectedAt: t0, GitCPUMSTotal: 10_000}
	cur := Snapshot{CollectedAt: t0.Add(60 * time.Second), GitCPUMSTotal: 40_000}
	d := cur.DeltaFrom(prev)
	if d.GitCPUMS != 30_000 {
		t.Fatalf("GitCPUMS delta = %d, want 30000", d.GitCPUMS)
	}
	p := cur.Properties(d)
	for name, want := range map[string]any{
		"git_cpu_ms_total": uint64(40_000),
		"git_cpu_ms_delta": uint64(30_000),
		// 30 CPU-seconds over 60 wall-seconds is half a core.
		"git_cpu_cores": float64(0.5),
	} {
		if got := p[name]; got != want {
			t.Errorf("Properties[%q] = %v (%T), want %v (%T)", name, got, got, want, want)
		}
	}
	// A restart resets the counter: clamp, never underflow.
	if d := (Snapshot{CollectedAt: t0.Add(time.Minute), GitCPUMSTotal: 5}).DeltaFrom(cur); d.GitCPUMS != 0 {
		t.Errorf("GitCPUMS delta after reset = %d, want 0", d.GitCPUMS)
	}
	// No interval, no rate.
	if got := cur.Properties(cur.DeltaFrom(Snapshot{GitCPUMSTotal: 1}))["git_cpu_cores"]; got != float64(-1) {
		t.Errorf("git_cpu_cores without an interval = %v, want -1", got)
	}
}
