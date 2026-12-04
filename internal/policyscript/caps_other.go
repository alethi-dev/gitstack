//go:build !linux

package policyscript

// capAddressSpace does nothing off Linux: macOS accepts RLIMIT_AS but
// does not enforce it, so the child's memory watchdog (watchMemory) is
// the cap there. Servers run on Linux; this is for development.
func capAddressSpace(uint64) error { return nil }
