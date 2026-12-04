package server

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestNavQueueCacheExpiresAfterTTL(t *testing.T) {
	t.Parallel()
	var c navQueueCache
	now := time.Now()
	if _, ok := c.get("u1", now); ok {
		t.Fatal("empty cache answered")
	}
	c.put("u1", []queueItem{{}, {}}, nil, now)
	if items, ok := c.get("u1", now.Add(navQueueTTL-time.Second)); !ok || len(items.items) != 2 {
		t.Fatalf("fresh entry = %v, %v", items, ok)
	}
	if _, ok := c.get("u1", now.Add(navQueueTTL)); ok {
		t.Fatal("expired entry still answered")
	}
}

// TestNavQueueCacheDrop pins that a dropped viewer's next badge evaluates
// afresh while other viewers keep their entries.
func TestNavQueueCacheDrop(t *testing.T) {
	t.Parallel()
	var c navQueueCache
	now := time.Now()
	c.drop("u1") // dropping from an empty cache is a no-op
	c.put("u1", []queueItem{{}}, nil, now)
	c.put("u2", []queueItem{{}}, nil, now)
	c.drop("u1")
	if _, ok := c.get("u1", now); ok {
		t.Fatal("dropped entry still answered")
	}
	if _, ok := c.get("u2", now); !ok {
		t.Fatal("drop removed another viewer's entry")
	}
}

func TestNavQueueCacheStaysBounded(t *testing.T) {
	t.Parallel()
	var c navQueueCache
	now := time.Now()
	for i := range navQueueCacheMax + 10 {
		c.put(strconv.Itoa(i), nil, nil, now)
	}
	if n := len(c.entries); n > navQueueCacheMax {
		t.Fatalf("cache grew to %d entries; cap %d", n, navQueueCacheMax)
	}
	if _, ok := c.get(strconv.Itoa(navQueueCacheMax+9), now); !ok {
		t.Fatal("newest entry was evicted")
	}
}

// The badge and popover count stacks, as the dashboard's Needs you rows do:
// a stack's later items fold into its first, highest-priority one, and the
// same branch name in another repo is another stack.
func TestQueuePerStackKeepsFirstItemPerStack(t *testing.T) {
	t.Parallel()
	pay := &registry.Repo{Namespace: "acme", Name: "pay"}
	web := &registry.Repo{Namespace: "acme", Name: "web"}
	items := []queueItem{
		{Reason: reasonLand, Repo: pay, Branch: "add-auth", ReviewID: "R24"},
		{Reason: reasonRequested, Repo: pay, Branch: "refund-api", ReviewID: "R27"},
		{Reason: reasonRequested, Repo: pay, Branch: "refund-api", ReviewID: "R28"},
		{Reason: reasonUpdated, Repo: pay, Branch: "add-auth", ReviewID: "R23"},
		{Reason: reasonRequested, Repo: web, Branch: "refund-api", ReviewID: "R5"},
	}
	got := queuePerStack(items)
	var ids []string
	for _, it := range got {
		ids = append(ids, it.ReviewID)
	}
	if want := "R24 R27 R5"; strings.Join(ids, " ") != want {
		t.Fatalf("queuePerStack = %v; want %s", ids, want)
	}
}

// The queue lists the issues assigned to the viewer after the reviews,
// and counts them.
func TestBuildNavQueueAssignedIssues(t *testing.T) {
	viewer := &users.User{Handle: "dev"}
	rec := registry.Repo{ID: "r1", Namespace: "acme", Name: "pay"}
	assigned := []issues.AssignedIssue{{RepoID: "r1", Key: "3", Ref: "I3", Title: "Refund webhook"}}
	q := buildNavQueue(viewer, nil, assigned, map[string]registry.Repo{"r1": rec})
	if q.Total != 1 || len(q.Groups) != 1 || q.Groups[0].Reason != views.NavQueueIssues {
		t.Fatalf("queue = %+v", q)
	}
	it := q.Groups[0].Items[0]
	if it.Label != "I3" || it.URL != "/acme/pay/issues/I3" || it.Meta != "acme/pay" {
		t.Fatalf("item = %+v", it)
	}
}
