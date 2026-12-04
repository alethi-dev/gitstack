package server

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestLoadBranchLogOptionShapedBranchCannotWriteFile is the regression test
// for the commits-listing injection: a branch name that is also a dangerous
// `git log` option (`--output=FILE`) must never be interpreted as a flag.
func TestLoadBranchLogOptionShapedBranchCannotWriteFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 2)
	const optionBranch = "--output=pwned.txt"
	fixtures.WriteHeadRef(t, bare, optionBranch, shas[1])

	got, _, err := loadBranchLog(context.Background(), testLocal(t, bare), testRepo(t, bare), optionBranch, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("option-shaped ref: %d commits, err %v; want 2, nil", len(got), err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "pwned.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("git log honored --output from the branch name (stat err=%v)", statErr)
	}
	got, _, err = loadBranchLog(context.Background(), testLocal(t, bare), testRepo(t, bare), "--output=pwned2.txt", 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("unknown option-shaped branch: %d commits, err %v", len(got), err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "pwned2.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("git log wrote a file from a non-ref option-shaped name (stat err=%v)", statErr)
	}
}

func TestLoadBranchLogTruncates(t *testing.T) {
	t.Parallel()
	bare, _ := fixtures.RepoLinearHistoryWithLanding(t, 3)
	got, truncated, err := loadBranchLog(context.Background(), testLocal(t, bare), testRepo(t, bare), "main", 2)
	if err != nil || len(got) != 2 || !truncated || got[0].Subject != "commit 3" {
		t.Fatalf("got %d commits truncated=%v err=%v", len(got), truncated, err)
	}
}

// commitStatsMap is the git side's CommitStats over fixed line counts.
type commitStatsMap map[string]gitserver.LineStats

func (m commitStatsMap) CommitStats(context.Context, gitserver.RepoID, []string) (map[string]gitserver.LineStats, error) {
	return m, nil
}

// TestBuildHistoryCommitsJoinsLandedTogether pins the commit rail: commits
// whose reviews landed in one land action are joined, with the time on the
// first; a commit from no review stands alone without a review chip. A
// commit with line counts shows them; one without shows none.
func TestBuildHistoryCommitsJoinsLandedTogether(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC)
	sha := func(i int) string { return "abcdef0123456789abcdef0123456789abcdef" + strconv.Itoa(10+i) }
	landedAt := func(id string, pos, i int) landedEntry {
		return landedEntry{At: at, Key: "land:L1", Rev: &store.Review{ReviewID: id, PositionInStack: pos, LandedCommitSHA: sha(i)}}
	}
	commits := []branchCommit{
		{SHA: sha(3), At: at, Author: "gitstack-server", Subject: "top"},
		{SHA: sha(2), At: at, Author: "gitstack-server", Subject: "bottom"},
		{SHA: sha(1), At: at.Add(-time.Hour), Author: "Pat", Subject: "direct push"},
	}
	all := joinLanded(commits, []landedEntry{landedAt("R2", 2, 3), landedAt("R1", 1, 2)})
	c := historyClock{Now: at, Loc: time.UTC}
	stats := commitStatsMap{sha(3): {Added: 4, Deleted: 1}}
	days, total, more, buckets := buildHistoryCommits(context.Background(), stats, repotest.RepoID("dev", "sandbox"), all, historyCommitsQuery{}, newHistoryPeople(nil), c)
	if total != 3 || more != "" || buckets == "" || len(days) != 1 || days[0].Summary != "3 commits" {
		t.Fatalf("days=%+v total=%d more=%q", days, total, more)
	}
	rows := days[0].Rows
	if rows[0].Rail != views.HistoryRailTop || rows[0].Time != "10:00" || rows[0].At != "2026-09-26T10:00:00Z" || rows[0].ReviewID != "R2" || rows[0].Adds != "+4" || rows[0].Dels != "-1" {
		t.Fatalf("row 0 = %+v", rows[0])
	}
	if rows[1].Rail != views.HistoryRailBottom || rows[1].Time != "" || rows[1].ReviewID != "R1" || rows[1].Adds != "" {
		t.Fatalf("row 1 = %+v", rows[1])
	}
	if rows[2].Rail != views.HistoryRailSolo || rows[2].ReviewID != "" || rows[2].Author.Handle != "Pat" || rows[2].Time != "09:00" {
		t.Fatalf("row 2 = %+v", rows[2])
	}
}
