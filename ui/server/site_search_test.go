package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The search index covers the changelog as well as the docs and blog, and
// carries what the results show beside a title: a post's date, an entry's
// date and gs release.
func TestSiteSearchIndex_Kinds(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/docs/search-index.json", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("index = %d", resp.StatusCode)
	}
	var records []struct {
		ID, Path, Hash, PageTitle, Source, Date, GSVersion string
	}
	if err := json.Unmarshal([]byte(body), &records); err != nil {
		t.Fatal(err)
	}
	byID := map[string]int{}
	kinds := map[string]int{}
	for i, r := range records {
		byID[r.ID] = i
		kinds[r.Source]++
	}
	if kinds["docs"] == 0 || kinds["blog"] == 0 || kinds["changelog"] != len(changelog.All()) {
		t.Errorf("records by kind = %v; want docs, blog and %d changelog", kinds, len(changelog.All()))
	}
	if i, ok := byID["blog/introducing-gitstack::what-gitstack-is"]; !ok {
		t.Error("no record for the introducing-gitstack post's what-gitstack-is section")
	} else if records[i].Date != "2026-07-29" {
		t.Errorf("blog section date = %q; want 2026-07-29", records[i].Date)
	}
	// Docs rows show no date, so docs records carry none.
	if i, ok := byID["docs/reviews::gs-review-list"]; !ok {
		t.Error("no record for the gs review list docs section")
	} else if records[i].Date != "" {
		t.Errorf("docs section date = %q; want none", records[i].Date)
	}
	i, ok := byID["changelog::stale-manifest-cleared"]
	if !ok {
		t.Fatal("no record for the stale-manifest-cleared entry")
	}
	if r := records[i]; r.Path != "changelog" || r.Hash != "stale-manifest-cleared" || r.Date != "2026-10-03" || r.GSVersion != "0.7.2" {
		t.Errorf("changelog record = %+v", r)
	}
}
