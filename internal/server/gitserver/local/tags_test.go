package local

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// CreateTag refuses up front, as invalid_tag, every name a tag push would
// refuse, before it takes the repo's write.
func TestCreateTagRefusesInvalidNames(t *testing.T) {
	st := NewStacks(t.TempDir(), StacksConfig{}, nil)
	for _, name := range []string{"", "-x", "a\tb", ".x", "a//b", "v@{1}", "x.", "a..b", "v1.lock", "v1/", "a b", "a~1"} {
		err := st.CreateTag(context.Background(), gitserver.CreateTagRequest{Repo: gitserver.RepoID{ID: "01J00000000000000000000TAG"}, Tag: name, SHA: "0123456789abcdef0123456789abcdef01234567"})
		var se *gitserver.StackError
		if !errors.As(err, &se) || se.Status != 400 || se.Code != "invalid_tag" {
			t.Errorf("CreateTag(%q) = %v; want 400 invalid_tag", name, err)
		}
	}
}
