package policyscript

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"syscall"
	"time"
)

// childMaxStack bounds a child goroutine's stack: Starlark has no
// recursion, but printing a deeply nested value recurses in Go.
const childMaxStack = 64 << 20

// watchEvery is how often a child's memory watchdog looks.
const watchEvery = 5 * time.Millisecond

// EvalMain is the child process of a Subprocess evaluator (the server's
// hidden policy-eval command): it caps its own memory (MemoryLimit), then
// reads a script and its inputs from stdin and writes their outcomes to
// stdout. It returns the process's exit code; running out of memory or a
// panic exits the process non-zero on its own.
func EvalMain(stdin io.Reader, stdout io.Writer) int {
	return evalMain(stdin, stdout, MemoryLimit)
}

func evalMain(stdin io.Reader, stdout io.Writer, limit uint64) int {
	if err := limitChild(limit); err != nil {
		fmt.Fprintf(os.Stderr, "policy-eval: %v\n", err)
		return 1
	}
	in := bufio.NewReader(stdin)
	out := bufio.NewWriter(stdout)
	var req evalRequest
	if err := readFrame(in, &req, maxInputBytes); err != nil {
		fmt.Fprintf(os.Stderr, "policy-eval: read the request: %v\n", err)
		return 1
	}
	p, cerr := Compile(req.Script)
	if err := writeOutcome(out, evalFrame{Err: wireOf(cerr)}); err != nil || cerr != nil {
		return exitOf(err)
	}
	for range req.Inputs {
		res, err, rerr := runFrame(in, p, req.Push)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "policy-eval: read an input: %v\n", rerr)
			return 1
		}
		if err := writeOutcome(out, frameOf(res, err)); err != nil {
			return exitOf(err)
		}
	}
	return 0
}

// runFrame reads one input, a PushInput when push, and runs p on it. rerr
// is the read's failure.
func runFrame(in io.Reader, p *Program, push bool) (res Result, err, rerr error) {
	if push {
		var input PushInput
		if rerr := readFrame(in, &input, maxInputBytes); rerr != nil {
			return Result{}, nil, rerr
		}
		res, err = p.RunPush(context.Background(), input)
		return res, err, nil
	}
	var input Input
	if rerr := readFrame(in, &input, maxInputBytes); rerr != nil {
		return Result{}, nil, rerr
	}
	res, err = p.Run(context.Background(), input)
	return res, err, nil
}

func exitOf(err error) int {
	if err != nil {
		fmt.Fprintf(os.Stderr, "policy-eval: write: %v\n", err)
		return 1
	}
	return 0
}

// writeOutcome writes f and flushes it, so the server sees each outcome
// as it is made. An outcome over maxOutcomeBytes is written as an error.
func writeOutcome(w *bufio.Writer, f evalFrame) error {
	b, err := encodeFrame(f)
	if err == nil && len(b)-4 > maxOutcomeBytes {
		err = errFrameTooLarge
	}
	if err != nil {
		b, err = encodeFrame(evalFrame{Err: &wireError{Msg: fmt.Sprintf("the script's result and prints are over %d MiB", maxOutcomeBytes>>20)}})
		if err != nil {
			return err
		}
	}
	if _, err := w.Write(b); err != nil {
		return err
	}
	return w.Flush()
}

// limitChild caps the child before it reads anything: limit bytes of
// address space beyond what the runtime holds now (Linux, capAddressSpace),
// the runtime's soft memory limit, a small GOMAXPROCS, a stack bound and
// the memory watchdog.
func limitChild(limit uint64) error {
	if err := capAddressSpace(limit); err != nil {
		return fmt.Errorf("cap the address space: %w", err)
	}
	debug.SetMemoryLimit(int64(limit)) //nolint:gosec // a constant well under MaxInt64
	debug.SetMaxStack(childMaxStack)
	runtime.GOMAXPROCS(2)
	held := memoryHeld()
	base := held()
	go watchMemory(held, base, limit)
	return nil
}

// watchMemory exits the process (exitOutOfMemory) once the runtime holds
// limit bytes more memory, not given back to the OS, than it did at
// start. It is the cap where RLIMIT_AS is not enforced (macOS), and a
// second one on Linux.
func watchMemory(held func() uint64, base, limit uint64) {
	for {
		if n := held(); n > base+limit {
			fmt.Fprintf(os.Stderr, "policy-eval: out of memory: %d MiB in use, limit %d MiB\n", (n-base)>>20, limit>>20)
			os.Exit(exitOutOfMemory)
		}
		time.Sleep(watchEvery)
	}
}

// memoryHeld reads the memory the runtime holds: mapped, less what it
// gave back to the OS.
func memoryHeld() func() uint64 {
	samples := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	return func() uint64 {
		metrics.Read(samples)
		total, released := samples[0].Value.Uint64(), samples[1].Value.Uint64()
		if released > total {
			return 0
		}
		return total - released
	}
}

// killedBySIGKILL reports whether the child exit is a SIGKILL.
func killedBySIGKILL(exit *exec.ExitError) bool {
	ws, ok := exit.Sys().(interface {
		Signaled() bool
		Signal() syscall.Signal
	})
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL
}
