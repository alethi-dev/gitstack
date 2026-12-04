package gitserver

import "fmt"

// Refusal is an operation the git side declined for a reason the caller
// shows the user, the way StackError does for stack operations. Code is
// the machine-readable reason clients already know (not_open,
// ci_branch_head, base_not_ancestor, ...).
type Refusal struct {
	Code    string
	Message string
}

func (e *Refusal) Error() string {
	return fmt.Sprintf("refused (%s): %s", e.Code, e.Message)
}

// StepError is an operation that failed at a named step, so the caller can
// keep reporting the step it always has ("git_init", "default_branch",
// "hook_install").
type StepError struct {
	Step string
	Err  error
}

func (e *StepError) Error() string { return e.Step + ": " + e.Err.Error() }

func (e *StepError) Unwrap() error { return e.Err }
