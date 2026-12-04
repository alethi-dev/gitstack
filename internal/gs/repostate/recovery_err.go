package repostate

import "fmt"

// Recovery is the error type returned by every guard in this package. It
// carries the recovery command separately so callers (status banner, push
// fallback) can re-render without parsing prose. Code, when set, is the
// stable snake_case code the --json error envelope reports.
type Recovery struct {
	Msg  string
	Next string
	Code string
}

// ErrorCode implements clierr.Coder.
func (e *Recovery) ErrorCode() string { return e.Code }

func (e *Recovery) Error() string {
	if e.Next == "" {
		return e.Msg
	}
	return fmt.Sprintf("%s\n  next: %s", e.Msg, e.Next)
}

// RecoveryErr is sugar for callers outside this package that want to emit
// the same shape without depending on the struct type.
func RecoveryErr(msg, next string) error {
	return &Recovery{Msg: msg, Next: next}
}

// CodedRecoveryErr is RecoveryErr with a stable code for --json output.
func CodedRecoveryErr(code, msg, next string) error {
	return &Recovery{Msg: msg, Next: next, Code: code}
}
