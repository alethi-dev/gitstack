package views

import (
	"testing"

	"github.com/alethi-dev/gitstack/marketing"
)

// Every docs page the bar's Docs menu names exists, drafts included, so
// renaming or dropping one fails here instead of quietly shrinking the menu.
func TestSiteDocsMenuSlugsExist(t *testing.T) {
	marketing.ServeFromDisk("../..") // the checkout's files, drafts served
	t.Cleanup(func() { marketing.ServeFromDisk("") })
	for _, slugs := range [][]string{siteDocsMenuGuides, siteDocsMenuReference, siteDocsMenuSelfHost} {
		for _, slug := range slugs {
			if _, _, ok := marketing.FindDoc(slug); !ok {
				t.Errorf("docs menu names %q, which is not a docs page", slug)
			}
		}
	}
}
