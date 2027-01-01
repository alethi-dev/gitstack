package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/rewritehistory"
)

func TestPrintRewriteReport(t *testing.T) {
	var r rewritehistory.Report
	if err := json.Unmarshal([]byte(`{"commits":1204,"rewritten":340,"first_rewritten":"4c1d09a11111","file_count":12,
		"files":[{"path":"docs/\u001b[2Jpartners.md","commits":38}],
		"refs":[{"name":"refs/heads/main","old":"9f2ab1022222","new":"77de0c433333","same_files":true},{"name":"refs/tags/v1","old":"a","new":"b"}],
		"unsigned":1,"diffs":[{"review_id":"R4"}],"comment_count":9,"blocking":["partners-page (R88, R89)"],
		"github":{"repo":"acme/site","branches":["main"],"rules":{"main":"a ruleset blocks it"},"pulls":[7,12],"pulls_unknown":1}}`), &r); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printRewriteReport(&out, r)
	for _, want := range []string{
		"commits rewritten    340 of 1204, the first is 4c1d09a\n", "partners.md (in 38 commits)\n", "and 11 more\n",
		"main  9f2ab10 to 77de0c4, same files\n", "tags/v1  a to b\n", "lost signature       1 commit\n", "1 patchset reads differently, of R4\n",
		"9 on files that change", "acme/site: 1 branch and 0 tags will be force-pushed\n", "refuses main       a ruleset blocks it\n",
		"#7, #12 keep the old commits; only GitHub Support can clear them\n", "1 pull request is at commits GitStack does not have", "in the way           partners-page (R88, R89)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Error("a file name reached the terminal unescaped")
	}
}

func TestPrintRewriteSteps(t *testing.T) {
	var rw rewritehistory.Rewrite
	if err := json.Unmarshal([]byte(`{"state":"switched","url":"https://x/rw1","applied_at":"2026-12-29T10:00:00Z","applied_by":"casey",
		"report":{"commits":3,"rewritten":2,"github":{"repo":"acme/site"}},
		"steps":{"marker":{"done_at":"2026-12-29T10:00:00Z"},"app":{"done_at":"2026-12-29T10:00:00Z","skipped_by":"x"},"github":{"error":"GitHub said no"}}}`), &rw); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printRewrite(&out, rw)
	for _, want := range []string{"applied, finishing, by casey\n", "old history closed off   done\n", "pages and checks         skipped\n",
		"GitHub                   retrying: GitHub said no\n", "old files released       waiting\n", "gs repo rewrite-history retry\n", "https://x/rw1\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
}
