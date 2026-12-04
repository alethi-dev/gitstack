package storagenode

import (
	"testing"
)

func TestRedactObjStore(t *testing.T) {
	if got := redactObjStore("s3://bucket/prefix/?secret=x"); got != "s3://bucket/prefix/" {
		t.Fatalf("redact: %q", got)
	}
}
