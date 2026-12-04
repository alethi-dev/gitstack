//go:build !linux && !darwin

package storagecore

// bootID is unknown here: ProcessHolder falls back to the process's id.
func bootID() string { return "" }
