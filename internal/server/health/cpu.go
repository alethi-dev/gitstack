package health

import (
	"syscall"
	"time"
)

// ChildCPU returns the user plus system CPU time of every child process this
// process has reaped. On the gitstack server every child is git, apart from
// a one-off uname that stripe-go runs at startup, and git reaps its own
// helpers (pack-objects, index-pack, the receive hooks), so their CPU rolls
// up into it. A child counts once it exits: a long clone lands in the
// interval it finishes. That includes gc: git's automatic gc, which
// receive-pack and fetch used to start detached (and so uncounted), is off
// for every server git command (gitcmd.HousekeepingConfig), and the git
// side's scheduled gc job runs `git gc` as an ordinary child instead.
func ChildCPU() (time.Duration, error) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ru); err != nil {
		return 0, err
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano()), nil
}
