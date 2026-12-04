//go:build unix

package gittest

import (
	"os"
	"syscall"
	"testing"
)

// OtherDeviceEnv names a folder on a file system of its own, for
// OtherDevice where /dev/shm is missing (macOS: a RAM disk, say).
const OtherDeviceEnv = "GITSTACK_TEST_OTHER_DEVICE"

// OtherDevice returns a fresh folder, removed when t ends, on a different
// file system from near. Production keeps the storage scratch off the
// data volume, so a rename from one into the other fails with EXDEV;
// laptops and CI keep both on one disk and never see it. It uses
// OtherDeviceEnv when set, else /dev/shm (a tmpfs on Linux). With
// neither on another device it skips the test, but fails it under CI,
// where a skip would hide the check.
func OtherDevice(t *testing.T, near string) string {
	t.Helper()
	dir, why := otherDevice(t, near)
	if why != "" {
		if os.Getenv("CI") != "" {
			t.Fatal(why)
		}
		t.Skip(why)
	}
	return dir
}

// MaybeOtherDevice is OtherDevice for a test that runs either way: "" when
// there is no other device.
func MaybeOtherDevice(t *testing.T, near string) string {
	t.Helper()
	dir, _ := otherDevice(t, near)
	return dir
}

func otherDevice(t *testing.T, near string) (dir, why string) {
	t.Helper()
	base := os.Getenv(OtherDeviceEnv)
	if base == "" {
		base = "/dev/shm"
	}
	nearDev, err := device(near)
	if err != nil {
		t.Fatalf("gittest: device of %s: %v", near, err)
	}
	if dev, err := device(base); err != nil || dev == nearDev {
		return "", "gittest: no folder on another file system than " + near + " (/dev/shm is missing or shares its disk); set " + OtherDeviceEnv
	}
	dir, err = os.MkdirTemp(base, "gittest-xdev-")
	if err != nil {
		t.Fatalf("gittest: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir, ""
}

func device(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, syscall.ENOTSUP
	}
	return uint64(st.Dev), nil // Dev is an int32 on macOS, a uint64 on Linux
}
