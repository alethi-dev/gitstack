package selfupdate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// NotWritableError means gs could not write the folder the running gs is
// in. The verified binary is at File; installing it needs the user's
// privileges.
type NotWritableError struct {
	Target string // the running gs
	File   string // the verified new gs
}

// ErrorCode implements clierr.Coder.
func (e *NotWritableError) ErrorCode() string { return "update_not_writable" }

func (e *NotWritableError) Error() string {
	return fmt.Sprintf("cannot write %s. The verified gs is at %s; install it with:\n  sudo install -m 0755 %s %s",
		filepath.Dir(e.Target), e.File, e.File, e.Target)
}

// Install replaces the binary at target with bin: it writes a temp file in
// target's folder, sets its mode through the descriptor, syncs it, and
// renames it over target, so target is never half-written. When the folder
// cannot be written it leaves bin in a new temp folder of the user's and
// returns a *NotWritableError naming it.
func Install(target string, bin []byte) error {
	dir := filepath.Dir(target)
	f, err := os.CreateTemp(dir, ".gs-update-*")
	if errors.Is(err, fs.ErrPermission) {
		return stage(target, bin)
	}
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := writeSynced(f, bin); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		if errors.Is(err, fs.ErrPermission) {
			return stage(target, bin)
		}
		return err
	}
	return nil
}

// writeSynced writes bin to f, makes it executable, syncs and closes it.
func writeSynced(f *os.File, bin []byte) error {
	_, werr := f.Write(bin)
	if werr == nil {
		werr = f.Chmod(0o755)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// stage writes bin to gs in a new temp folder, for the user to install.
func stage(target string, bin []byte) error {
	dir, err := os.MkdirTemp("", "gs-update-")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "gs"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	if err := writeSynced(f, bin); err != nil {
		return err
	}
	return &NotWritableError{Target: target, File: f.Name()}
}
