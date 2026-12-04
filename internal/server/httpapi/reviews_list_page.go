package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// errBadCursor is every cursor the list cannot continue from.
var errBadCursor = errors.New("cursor is malformed or was issued for other filters; start again without it")

// reviewListCursor is where a walk of the paged list stands: the last
// listed row's sort key. It is sent as opaque base64url JSON.
type reviewListCursor struct {
	V int `json:"v"`
	// U is the last row's time in the walk's order (updated_at, or
	// activity_at with sort=activity), UTC RFC 3339; N is its number.
	U string `json:"u"`
	N int    `json:"n"`
	// F is the walk's filters (reviewListQuery.filterKey).
	F string `json:"f"`
}

// reviewListKey is a review's place in the paged list's order.
type reviewListKey struct {
	at  time.Time
	num int
}

// before reports whether a lists ahead of b: newer time first, ties
// broken by review number, highest first.
func (a reviewListKey) before(b reviewListKey) bool {
	if !a.at.Equal(b.at) {
		return a.at.After(b.at)
	}
	return a.num > b.num
}

// listKey is rv's place in the order, at the time at gives it
// (store.Review.UpdatedAt or ActivityAt). A time that does not parse
// reads as the zero time, which sorts last and round-trips through a
// cursor.
func listKey(rv *store.Review, at func(*store.Review) string) reviewListKey {
	t, err := time.Parse(time.RFC3339Nano, at(rv))
	if err != nil {
		t = time.Time{}
	}
	return reviewListKey{at: t, num: reviewNumber(rv.ReviewID)}
}

// reviewListPage is one page of matched, newest first by the time at
// gives each review (keyset paging, docs/api/reviews.md "Paging"). With a
// cursor it starts at the first review that sorts after the cursor's key,
// as the reviews are now. It returns the page and the cursor for the next
// one ("" on the last).
func reviewListPage(matched []*store.Review, q reviewListQuery, at func(*store.Review) string) (page []*store.Review, next string, err error) {
	var from *reviewListKey
	if q.cursor != "" {
		c, err := decodeReviewListCursor(q.cursor)
		if err != nil || c.F != q.filterKey() {
			return nil, "", errBadCursor
		}
		t, err := time.Parse(time.RFC3339Nano, c.U)
		if err != nil {
			return nil, "", errBadCursor
		}
		from = &reviewListKey{at: t, num: c.N}
	}

	keys := make(map[*store.Review]reviewListKey, len(matched))
	sorted := make([]*store.Review, len(matched))
	copy(sorted, matched)
	for _, rv := range sorted {
		keys[rv] = listKey(rv, at)
	}
	sort.SliceStable(sorted, func(i, j int) bool { return keys[sorted[i]].before(keys[sorted[j]]) })

	start := 0
	if from != nil {
		start = sort.Search(len(sorted), func(i int) bool { return from.before(keys[sorted[i]]) })
	}
	end := min(start+q.limit, len(sorted))
	page = sorted[start:end]
	if end == len(sorted) {
		return page, "", nil
	}
	last := keys[page[len(page)-1]]
	b, err := json.Marshal(reviewListCursor{
		V: 1,
		U: last.at.UTC().Format(time.RFC3339Nano),
		N: last.num,
		F: q.filterKey(),
	})
	if err != nil {
		return nil, "", err
	}
	return page, base64.RawURLEncoding.EncodeToString(b), nil
}

func decodeReviewListCursor(s string) (reviewListCursor, error) {
	var c reviewListCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.V != 1 {
		return c, errBadCursor
	}
	return c, nil
}

// reviewNumber is the number in an R<n> id, or -1.
func reviewNumber(id string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "R"))
	if err != nil {
		return -1
	}
	return n
}
