//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"testing"
)

// gs repo create --visibility public makes a repo anyone can fetch; with
// no flag the repo is private and an anonymous fetch is refused.
func TestRepoCreateVisibility(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	public := fmt.Sprintf("pubcreate%d", n)
	private := fmt.Sprintf("privcreate%d", n)
	if out, err := runGS("", "repo", "create", "--seed", "--visibility", "public", public); err != nil {
		t.Fatalf("gs repo create --visibility public: %v\n%s", err, out)
	}
	if out, err := runGS("", "repo", "create", "--seed", private); err != nil {
		t.Fatalf("gs repo create: %v\n%s", err, out)
	}
	if out, err := runGS("", "repo", "create", "--visibility", "secret", "nope"); err == nil {
		t.Fatalf("--visibility secret was accepted:\n%s", out)
	}

	anonymousFetch := func(name string) int {
		res, err := http.Get(serverURL + "/alice/" + name + ".git/info/refs?service=git-upload-pack")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := anonymousFetch(public); got != http.StatusOK {
		t.Errorf("anonymous fetch of the public repo = %d; want 200", got)
	}
	if got := anonymousFetch(private); got == http.StatusOK {
		t.Errorf("anonymous fetch of the private repo = 200; want it refused")
	}
}
