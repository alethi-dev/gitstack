package githubapp

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// ListCIBranches reads GitHub's refs under heads/gitstack/ci/ and answers
// each branch by the part after the prefix.
func TestListCIBranches(t *testing.T) {
	p, _ := protectionTestProvider(t, map[string]func(http.ResponseWriter){
		"GET /repos/o/r/git/matching-refs/heads/gitstack/ci/?per_page=100": respond(200,
			`[{"ref":"refs/heads/gitstack/ci/01JREQ","object":{"sha":"aaa"}},{"ref":"refs/heads/gitstack/ci/R7","object":{"sha":"bbb"}}]`),
	})
	got, err := p.ListCIBranches(context.Background(), registry.GitHubLink{Owner: "o", Repo: "r", InstallationID: 42})
	if err != nil {
		t.Fatal(err)
	}
	want := []CIBranch{{Name: "01JREQ", SHA: "aaa"}, {Name: "R7", SHA: "bbb"}}
	if !slices.Equal(got, want) {
		t.Fatalf("ListCIBranches = %+v, want %+v", got, want)
	}
}
