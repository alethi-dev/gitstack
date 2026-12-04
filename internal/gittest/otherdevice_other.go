//go:build !unix

package gittest

import (
	"os"
	"testing"
)

// OtherDeviceEnv names a folder on a file system of its own; see the unix
// OtherDevice.
const OtherDeviceEnv = "GITSTACK_TEST_OTHER_DEVICE"

// OtherDevice has no device ids to compare here: it skips the test, or
// fails it under CI.
func OtherDevice(t *testing.T, near string) string {
	t.Helper()
	msg := "gittest: no device ids on this platform to find a folder on another file system"
	if os.Getenv("CI") != "" {
		t.Fatal(msg)
	}
	t.Skip(msg)
	return ""
}

// MaybeOtherDevice is OtherDevice for a test that runs either way: always
// "" here.
func MaybeOtherDevice(t *testing.T, near string) string { return "" }
