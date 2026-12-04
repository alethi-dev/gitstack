package nodes

import (
	"testing"

	"github.com/grindlemire/graft"
)

func TestDeps(t *testing.T) {
	graft.AssertDepsValid(t, "../../..")
}
