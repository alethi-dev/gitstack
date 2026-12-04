//go:build !darwin

package gittest

import "errors"

// cloneTree has no copy-on-write clone to offer here; copyTree copies.
func cloneTree(src, dst string) error {
	return errors.ErrUnsupported
}
