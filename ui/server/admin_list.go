package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/ui/views"
)

// Shared plumbing for the segmented admin tables (/admin/users and
// /admin/repos): reading the query params against their allowed values,
// building the segment tiles and sort headers from one adminListParams so
// every link keeps the rest of the state, and the time labels.

// adminSortSpec is one sortable column: its ?sort= key and the direction a
// first click sorts by (newest or biggest first for times and counts, A to
// Z for names).
type adminSortSpec struct {
	key         string
	defaultDesc bool
}

// adminListQuery is a table request's parsed params. Unknown values fall
// back to the defaults, so a hand-edited URL renders the default view
// rather than an error.
type adminListQuery struct {
	q       string
	segment string
	sort    string
	desc    bool
	page    int
}

// parseAdminListQuery reads ?q=, ?segment=, ?sort=, ?dir=, and ?page=.
// segments[0] and sorts[0] are the defaults.
func parseAdminListQuery(r *http.Request, segments []string, sorts []adminSortSpec) adminListQuery {
	v := r.URL.Query()
	lq := adminListQuery{
		q:       strings.TrimSpace(v.Get("q")),
		segment: segments[0],
		sort:    sorts[0].key,
		desc:    sorts[0].defaultDesc,
		page:    adminPageQuery(r),
	}
	for _, s := range segments {
		if v.Get("segment") == s {
			lq.segment = s
		}
	}
	for _, s := range sorts {
		if v.Get("sort") == s.key {
			lq.sort, lq.desc = s.key, s.defaultDesc
		}
	}
	switch v.Get("dir") {
	case "asc":
		lq.desc = false
	case "desc":
		lq.desc = true
	}
	return lq
}

// adminParamOneOf returns v when it is one of allowed, "" otherwise.
func adminParamOneOf(v string, allowed ...string) string {
	if slices.Contains(allowed, v) {
		return v
	}
	return ""
}

// params renders the query's non-default state (never the page) onto base,
// the anchor every link on the page is built from. extra are the page's own
// filters (plan, visibility) as name/value pairs, "" meaning unset.
func (lq adminListQuery) params(base string, sorts []adminSortSpec, segments []string, extra ...string) adminListParams {
	p := newAdminListParams(base).with("q", lq.q)
	if lq.segment != segments[0] {
		p = p.with("segment", lq.segment)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		p = p.with(extra[i], extra[i+1])
	}
	if lq.sort != sorts[0].key || lq.desc != sorts[0].defaultDesc {
		p = p.with("sort", lq.sort)
		for _, s := range sorts {
			if s.key == lq.sort && s.defaultDesc != lq.desc {
				p = p.with("dir", adminDirParam(lq.desc))
			}
		}
	}
	return p
}

func adminDirParam(desc bool) string {
	if desc {
		return "desc"
	}
	return "asc"
}

// adminSortURL is a header's link: the active column flips direction, any
// other column sorts by its own default direction. The page resets.
func adminSortURL(p adminListParams, spec adminSortSpec, sorts []adminSortSpec, lq adminListQuery) string {
	desc := spec.defaultDesc
	if spec.key == lq.sort {
		desc = !lq.desc
	}
	p = p.with("sort", "").with("dir", "")
	if spec.key != sorts[0].key || desc != sorts[0].defaultDesc {
		p = p.with("sort", spec.key)
		if desc != spec.defaultDesc {
			p = p.with("dir", adminDirParam(desc))
		}
	}
	return p.url(1)
}

// adminColumns fills in the header row's sort state: a column whose Key
// has a sort spec links to that sort, the rest render plain.
func adminColumns(p adminListParams, lq adminListQuery, sorts []adminSortSpec, cols []views.AdminColumn) []views.AdminColumn {
	out := make([]views.AdminColumn, 0, len(cols))
	for _, col := range cols {
		for _, spec := range sorts {
			if spec.key == col.Key {
				col.SortURL = adminSortURL(p, spec, sorts, lq)
				col.Active = spec.key == lq.sort
				col.Desc = lq.desc
			}
		}
		out = append(out, col)
	}
	return out
}

// adminHiddenFor lists the params a toolbar form must carry through a
// submit: everything in p except the ones the form's own controls set.
func adminHiddenFor(p adminListParams, controls ...string) []views.AdminParam {
	var out []views.AdminParam
	for _, k := range []string{"segment", "sort", "dir"} {
		if v := p.get(k); v != "" && !slices.Contains(controls, k) {
			out = append(out, views.AdminParam{Name: k, Value: v})
		}
	}
	return out
}

// adminRelative renders how long before now t was, in words: "just now",
// "4 min ago", "3 hours ago", "yesterday", "5 days ago", then the date once
// it is more than a month back.
func adminRelative(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min ago"
	case d < 2*time.Hour:
		return "1 hour ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " hours ago"
	case d < 48*time.Hour:
		return "yesterday"
	case d < 31*24*time.Hour:
		return strconv.Itoa(int(d/(24*time.Hour))) + " days ago"
	default:
		return adminHumanDate(t)
	}
}

// adminHumanDate is the date form the tables use ("Sep 15, 2026").
func adminHumanDate(t time.Time) string {
	return t.UTC().Format("Jan 2, 2006")
}

// adminFullTime is the title-attribute form of a timestamp.
func adminFullTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

// adminDateCell renders a stored timestamp as the table date plus its full
// title form; an unparseable value passes through in both.
func adminDateCell(ts string) (label, title string) {
	t, ok := parseSettingsTime(ts)
	if !ok {
		if ts == "" {
			return "-", ""
		}
		return ts, ts
	}
	return adminHumanDate(t), adminFullTime(t)
}
