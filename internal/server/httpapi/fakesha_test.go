package httpapi

import (
	"crypto/sha1"
	"fmt"
)

// fakeSHA derives a distinct, store-valid 40-hex object id from a label. The
// review store refuses any SHA field that is not a full hex object id, so
// fixtures that only need a placeholder value (never a real object) use this
// instead of short tags like "aa" or "tip".
func fakeSHA(label string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(label)))
}
