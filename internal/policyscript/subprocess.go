package policyscript

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Running a script in a child process. Starlark bounds a script's steps,
// not its memory nor the work one step does: `[None] * 1000000000` is one
// step that allocates 16 GiB, and a review's own policy.star runs on the
// server for anyone who can push a review (the self-check). So a server
// evaluates every script in a child (Subprocess, EvalMain) that caps its
// own memory and that the server kills past a wall-clock limit; whatever
// the script does, the server sees an *Error.

// DefaultTimeout bounds each stage of a child's work: starting and
// compiling the script (its top-level code), then each run of review(r).
// A run's step budget (DefaultMaxSteps) is a quarter of a second at most,
// so three seconds leaves room for a loaded server and the child's start,
// and still stops a script whose single steps do unbounded work.
const DefaultTimeout = 3 * time.Second

// MemoryLimit is how much memory a child may use beyond what its runtime
// held at start: enough for a script that walks a 20,000-file stack and a
// 1 MiB diff many times over, far below what one bad script could take
// from a shared server. On Linux it is the address-space limit
// (RLIMIT_AS), which the kernel enforces on every allocation; elsewhere
// (macOS, dev only, where RLIMIT_AS is not enforced) a watchdog reads the
// runtime's mapped memory every few milliseconds and exits past it, which
// lets a fast allocation run over briefly. On both, the runtime's soft
// limit (debug.SetMemoryLimit) makes the GC work to stay under it.
const MemoryLimit = 1 << 30

// exitOutOfMemory is the child's exit code when its memory watchdog
// stops it.
const exitOutOfMemory = 3

// DefaultBudget bounds one Evaluate call, every child it starts counted,
// so one repo's script holds an evaluation slot (MaxConcurrent) for that
// long at most. It leaves a compile and a full Timeout for the first
// input, so every call makes progress; inputs it leaves unrun fail with
// ErrUnavailable, which is never memoized, and run on the next call.
const DefaultBudget = 10 * time.Second

// Frame bounds: one input (a 1 MiB diff and a large stack's file lists
// fit easily) and one outcome. A script that returns or prints more than
// maxOutcomeBytes gets an error in place of its result; the result limits
// (MaxResultTextBytes, MaxResultHandles) and the print cap keep a sound
// result well under it.
const (
	maxInputBytes   = 256 << 20
	maxOutcomeBytes = 1 << 20
	maxStderrBytes  = 8 << 10
)

// Subprocess is the Evaluator a server installs (UseEvaluator): each
// evaluation starts Path with Args (the server's own binary and
// "policy-eval", which runs EvalMain), writes it the script and the
// inputs, and reads one outcome per input. The child gets an empty
// environment and no file descriptors but its standard three.
//
// A child that runs out of memory (MemoryLimit), runs past Timeout,
// crashes or writes something unreadable fails the input it was running
// with an *Error saying so; the inputs before it keep their results, and
// a new child runs the rest. One that does so while compiling fails the
// script (Evaluation.Compile).
type Subprocess struct {
	Path string
	Args []string
	// Env is the child's whole environment; nil is empty.
	Env []string
	// Timeout bounds each stage (DefaultTimeout when 0).
	Timeout time.Duration
	// Budget bounds one Evaluate call (DefaultBudget when 0).
	Budget time.Duration
}

var _ PushEvaluator = (*Subprocess)(nil)

// Evaluate implements Evaluator.
func (s *Subprocess) Evaluate(ctx context.Context, src []byte, ins []Input) (Evaluation, error) {
	return s.evaluate(ctx, src, false, frames(ins))
}

// EvaluatePush implements PushEvaluator: push(p) on each of ins, with the
// limits Evaluate has.
func (s *Subprocess) EvaluatePush(ctx context.Context, src []byte, ins []PushInput) (Evaluation, error) {
	return s.evaluate(ctx, src, true, frames(ins))
}

// frames are ins as the values written to a child, one frame each.
func frames[T any](ins []T) []any {
	out := make([]any, len(ins))
	for i := range ins {
		out[i] = ins[i]
	}
	return out
}

// evaluate runs src on ins, Input frames or, when push, PushInput frames.
func (s *Subprocess) evaluate(ctx context.Context, src []byte, push bool, ins []any) (Evaluation, error) {
	var ev Evaluation
	deadline := time.Now().Add(s.budget())
	done := 0
	for first := true; first || done < len(ins); first = false {
		r, err := s.spawn(ctx, src, push, ins[done:], deadline)
		if err != nil {
			return Evaluation{}, err
		}
		if r.overBudget {
			if first && !r.compiled {
				return Evaluation{}, fmt.Errorf("%w: the policy script's evaluation ran past its budget (%s)", ErrUnavailable, s.budget())
			}
			ev.Outcomes = append(ev.Outcomes, r.outcomes...)
			for len(ev.Outcomes) < len(ins) {
				ev.Outcomes = append(ev.Outcomes, Outcome{Err: fmt.Errorf("%w: the policy script's evaluation ran past its budget (%s); it runs again on the next request", ErrUnavailable, s.budget())})
			}
			return ev, nil
		}
		if first && (r.compileErr != nil || !r.compiled) {
			ev.Compile = r.compileErr
			if ev.Compile == nil {
				ev.Compile = r.failure
			}
			return ev, nil
		}
		ev.Outcomes = append(ev.Outcomes, r.outcomes...)
		done += len(r.outcomes)
		if done < len(ins) {
			// The child stopped on the input at done: that input fails,
			// and a new child runs the rest.
			failure := r.failure
			if r.compileErr != nil {
				failure = errorOf(r.compileErr)
			}
			if failure == nil {
				failure = &Error{Msg: "the script's evaluation stopped early"}
			}
			ev.Outcomes = append(ev.Outcomes, Outcome{Err: failure})
			done++
		}
	}
	return ev, nil
}

// spawnResult is what one child answered before it exited.
type spawnResult struct {
	// compiled: the child reported its compile, an error (compileErr) or
	// not.
	compiled   bool
	compileErr error
	outcomes   []Outcome
	// failure is why the child stopped before answering every input.
	failure *Error
	// overBudget: the child was stopped at the Evaluate call's deadline,
	// not for anything the input it was running did.
	overBudget bool
}

func (s *Subprocess) budget() time.Duration {
	if s.Budget > 0 {
		return s.Budget
	}
	return DefaultBudget
}

func (s *Subprocess) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return DefaultTimeout
}

// spawn runs one child on src and ins (PushInput frames when push). err
// is ctx's (the run was canceled) or ErrUnavailable's (the child could
// not start).
func (s *Subprocess) spawn(ctx context.Context, src []byte, push bool, ins []any, deadline time.Time) (spawnResult, error) {
	var r spawnResult
	if !time.Now().Before(deadline) {
		r.overBudget = true
		return r, nil
	}
	cmd := exec.Command(s.Path, s.Args...) //nolint:gosec // the server's own binary
	cmd.SysProcAttr = childProcAttr()
	cmd.Env = s.Env
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	cmd.Dir = "/"
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	stderr := &headWriter{max: maxStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return r, fmt.Errorf("%w: start %s: %v", ErrUnavailable, s.Path, err)
	}
	var timedOut, overBudget, wasCanceled, killedGarbled atomic.Bool
	kill := func(flag *atomic.Bool) {
		flag.Store(true)
		_ = cmd.Process.Kill()
	}
	timeout := s.timeout()
	// stage is how long the next stage may take: Timeout, or what is left
	// of the call's budget when that is less. A kill at the budget is the
	// call's, not the input's.
	stage := func() (time.Duration, *atomic.Bool) {
		if left := time.Until(deadline); left < timeout {
			return max(left, 0), &overBudget
		}
		return timeout, &timedOut
	}
	d, flag := stage()
	timer := time.AfterFunc(d, func() { kill(flag) })
	stopCtx := context.AfterFunc(ctx, func() { kill(&wasCanceled) })

	var wg sync.WaitGroup
	wg.Go(func() {
		// A write error means the child stopped reading: it exited, and
		// its exit says why.
		w := bufio.NewWriter(stdin)
		err := writeFrame(w, evalRequest{Script: src, Inputs: len(ins), Push: push})
		for i := 0; err == nil && i < len(ins); i++ {
			err = writeFrame(w, ins[i])
		}
		if err == nil {
			_ = w.Flush()
		}
		_ = stdin.Close()
	})

	br := bufio.NewReader(stdout)
	var readErr error
	for {
		var f evalFrame
		if readErr = readFrame(br, &f, maxOutcomeBytes); readErr != nil {
			break
		}
		timer.Stop()
		d, flag := stage()
		timer = time.AfterFunc(d, func() { kill(flag) })
		if !r.compiled {
			r.compiled = true
			if f.Err != nil {
				r.compileErr = f.Err.error()
				break
			}
		} else {
			r.outcomes = append(r.outcomes, f.outcome())
		}
		if len(r.outcomes) == len(ins) {
			break
		}
	}
	complete := r.compiled && (r.compileErr != nil || len(r.outcomes) == len(ins))
	garbled := errors.Is(readErr, errGarbled)
	if garbled && !timedOut.Load() && !wasCanceled.Load() {
		kill(&killedGarbled)
	}
	waitErr := cmd.Wait()
	timer.Stop()
	stopCtx()
	wg.Wait()
	if complete {
		return r, nil
	}
	switch {
	case wasCanceled.Load() && ctx.Err() != nil:
		return r, canceled(ctx.Err())
	case overBudget.Load():
		r.overBudget = true
	case timedOut.Load():
		r.failure = &Error{Msg: fmt.Sprintf("the script ran past its time limit (%s)", timeout)}
	case killedGarbled.Load():
		r.failure = &Error{Msg: "the script's evaluation failed: unreadable output: " + readErr.Error()}
	case outOfMemory(waitErr, stderr.String()):
		r.failure = &Error{Msg: fmt.Sprintf("the script ran out of memory (limit %d MiB)", MemoryLimit>>20)}
	default:
		r.failure = &Error{Msg: "the script's evaluation failed: " + crashReason(waitErr, stderr.String())}
	}
	return r, nil
}

// outOfMemory reports whether a child that exited with waitErr and wrote
// stderr ran out of memory: its watchdog stopped it, the runtime could
// not map more (RLIMIT_AS), or the kernel's OOM killer sent SIGKILL (the
// server's own kills are told apart before this).
func outOfMemory(waitErr error, stderr string) bool {
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		if exit.ExitCode() == exitOutOfMemory {
			return true
		}
		if killedBySIGKILL(exit) {
			return true
		}
	}
	return strings.Contains(stderr, "out of memory") || strings.Contains(stderr, "cannot allocate memory") ||
		strings.Contains(stderr, "errno=12")
}

// crashReason is a crashed child's first line of runtime error, else its
// exit status.
func crashReason(waitErr error, stderr string) string {
	for line := range strings.SplitSeq(stderr, "\n") {
		if strings.HasPrefix(line, "fatal error: ") || strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "runtime: ") {
			if len(line) > 200 {
				line = line[:200]
			}
			return line
		}
	}
	if waitErr != nil {
		return waitErr.Error()
	}
	return "it exited before answering"
}

// headWriter keeps the first max bytes written to it.
type headWriter struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func (h *headWriter) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room := h.max - h.buf.Len(); room > 0 {
		h.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (h *headWriter) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.buf.String()
}

// The wire between a server and its child: frames of a 4-byte big-endian
// length and a gob value. Gob, not JSON, since JSON would replace the
// invalid UTF-8 a diff line or commit message may hold, and the script
// must see the bytes the in-process run sees. The server writes an
// evalRequest and then Inputs Input frames (PushInput frames when Push);
// the child answers an evalFrame for the compile (Err set when it failed,
// and then nothing more), then one per input.

type evalRequest struct {
	Script []byte
	Inputs int
	// Push: the inputs are ref updates for push(p).
	Push bool
}

type evalFrame struct {
	Result Result
	Err    *wireError
	// Bypass carries Result.OwnersBypass, and AgentsBypass
	// Result.AgentsBypass: gob sends no zero value, so a pointer to false
	// would arrive as nil. 0 is unset, 1 false, 2 true.
	Bypass       uint8
	AgentsBypass uint8
}

// frameOf is a run's outcome as a frame.
func frameOf(res Result, err error) evalFrame {
	return evalFrame{Result: res, Err: wireOf(err), Bypass: wireBool(res.OwnersBypass), AgentsBypass: wireBool(res.AgentsBypass)}
}

// wireBool is b as a frame carries it: 0 unset, 1 false, 2 true.
func wireBool(b *bool) uint8 {
	switch {
	case b == nil:
		return 0
	case *b:
		return 2
	}
	return 1
}

// unwireBool is wireBool's inverse.
func unwireBool(b uint8) *bool {
	if b == 0 {
		return nil
	}
	return new(b == 2)
}

// outcome is the frame's run outcome.
func (f evalFrame) outcome() Outcome {
	res := f.Result
	res.OwnersBypass = unwireBool(f.Bypass)
	res.AgentsBypass = unwireBool(f.AgentsBypass)
	return Outcome{Result: res, Err: f.Err.error()}
}

// wireError is an *Error on the wire.
type wireError struct {
	Pos, Msg string
}

func wireOf(err error) *wireError {
	if err == nil {
		return nil
	}
	e := errorOf(err)
	return &wireError{Pos: e.Pos, Msg: e.Msg}
}

func (w *wireError) error() error {
	if w == nil {
		return nil
	}
	return &Error{Pos: w.Pos, Msg: w.Msg}
}

// errorOf is err as an *Error.
func errorOf(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Msg: err.Error()}
}

var (
	errFrameTooLarge = errors.New("frame too large")
	// errGarbled is a frame that arrived whole but could not be read.
	errGarbled = errors.New("unreadable frame")
)

// encodeFrame is v as a frame.
func encodeFrame(v any) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 0})
	if err := gob.NewEncoder(&buf).Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b)-4 > 1<<31 {
		return nil, errFrameTooLarge
	}
	binary.BigEndian.PutUint32(b[:4], uint32(len(b)-4)) //nolint:gosec // bounded above
	return b, nil
}

func writeFrame(w io.Writer, v any) error {
	b, err := encodeFrame(v)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// readFrame decodes one frame of at most max bytes into v.
func readFrame(r io.Reader, v any, max int) error {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(n[:])
	if uint64(size) > uint64(max) {
		return fmt.Errorf("%w: %w: %d bytes", errGarbled, errFrameTooLarge, size)
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	if err := gob.NewDecoder(bytes.NewReader(buf)).Decode(v); err != nil {
		return fmt.Errorf("%w: %v", errGarbled, err)
	}
	return nil
}
