package policyscript

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// childProcAttr has the kernel kill a child when the server that started
// it dies, so a crashed server leaves no evaluation running.
func childProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// capAddressSpace sets RLIMIT_AS to the process's address space now
// (VmSize: the runtime reserves a few hundred MiB of it at start, little
// of it backed) plus limit, so any allocation past limit fails and the
// runtime exits with "out of memory".
func capAddressSpace(limit uint64) error {
	vsz, err := vmSize()
	if err != nil {
		return err
	}
	lim := vsz + limit
	return unix.Setrlimit(unix.RLIMIT_AS, &unix.Rlimit{Cur: lim, Max: lim})
}

// vmSize is the process's address space in bytes, from /proc/self/status.
func vmSize() (uint64, error) {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "VmSize:")
		if !ok {
			continue
		}
		kb, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse VmSize %q: %w", rest, err)
		}
		return kb << 10, nil
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("no VmSize in /proc/self/status")
}
