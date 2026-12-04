package server

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The facts cache is bounded by the bytes its facts hold, not only by
// entries: a repo whose open reviews change many files evicts the oldest
// entries, and a replaced entry counts only its new size.
func TestRepoFactsCacheBoundedByBytes(t *testing.T) {
	c := &repoFactsCacheStore{entries: map[gitserver.RepoID]repoFactsEntry{}}
	bigFacts := func() *repoFacts {
		var files []policyscript.File
		for range 1024 {
			files = append(files, policyscript.File{Path: strings.Repeat("p", 16<<10)})
		}
		return &repoFacts{PolicyChanges: map[string]gitserver.PolicyChange{"R1": {Change: policyscript.Change{StackFiles: files}}}}
	}
	big := bigFacts()
	if n := big.size(); n < 16<<20 || n > repoFactsCacheMaxBytes {
		t.Fatalf("big facts size %d; want over 16 MiB and under the bound", n)
	}
	id := func(name string) gitserver.RepoID { return gitserver.RepoIDFor(name, "acme", name) }
	has := func(name string) bool {
		_, ok := c.get(id(name))
		return ok
	}
	put := func(name string) { c.put(id(name), repoFactsEntry{facts: big, size: big.size()}) }
	put("a")
	put("a")
	put("b")
	put("c")
	if len(c.entries) != 3 || c.bytes != 3*big.size() {
		t.Fatalf("cache = %d entries, %d bytes; want 3, %d", len(c.entries), c.bytes, 3*big.size())
	}
	put("d")
	put("e")
	if has("a") || c.bytes > repoFactsCacheMaxBytes {
		t.Errorf("cache over its byte bound: %d entries, %d bytes, a kept %v", len(c.entries), c.bytes, has("a"))
	}
	if !has("e") {
		t.Error("newest entry evicted")
	}
}
