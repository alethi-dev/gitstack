package server

import (
	"strings"

	"github.com/alethi-dev/gitstack/changelog"
)

// changelogSearchRecords is the changelog's part of the site search index:
// one record per entry, its summary and body as the text, linking to the
// entry's anchor on /changelog. The index is built once per process from
// the embedded entries (changelog.All), the same ones the page lists.
func changelogSearchRecords(entries []changelog.Entry) []searchRecord {
	out := make([]searchRecord, 0, len(entries))
	for _, e := range entries {
		body := e.Summary
		if text := searchText(e.Body); text != "" {
			body += "\n" + text
		}
		out = append(out, searchRecord{
			ID:        "changelog::" + e.Slug,
			Path:      "changelog",
			Hash:      e.Slug,
			PageTitle: e.Title,
			Body:      strings.TrimSpace(body),
			Source:    "changelog",
			Date:      e.DateString(),
			GSVersion: changelogVersion(e),
		})
	}
	return out
}
