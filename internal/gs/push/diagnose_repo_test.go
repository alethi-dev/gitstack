package push

import "testing"

// A push to an archived repo, from the hook or the transport's refusal,
// names the repo and the owner's way out.
func TestDiagnoseRepoArchived(t *testing.T) {
	for _, stderr := range []string{
		"remote: gs-repo-archived: acme/web-archive is archived, so it is read-only\nremote: an owner can unarchive it: gs repo unarchive acme/web-archive\n ! [remote rejected] main -> main (pre-receive hook declined)\n",
		"remote: gs-repo-archived: acme/web-archive is archived, so it is read-only\nfatal: unable to access 'https://gitstack.example/acme/web-archive.git/': The requested URL returned error: 403\n",
	} {
		d := Diagnose(stderr, "https://gitstack.example")
		if d == nil || d.Code != "repo_archived" || d.Msg != "push rejected: acme/web-archive is archived, so it is read-only" ||
			d.Next != "gs repo unarchive acme/web-archive   (repo owners)" {
			t.Fatalf("Diagnose(%q) = %+v", stderr, d)
		}
	}
}

// A push from a clone of a renamed repo into the repo that took its name
// is told where to point the clone.
func TestDiagnoseUnrelatedHistory(t *testing.T) {
	stderr := "remote: error: unrelated_history: feature shares no history with acme/web.\n" +
		"remote: This name belonged to the repo now at acme/web-archive; your clone may still point here.\n" +
		"remote: Point it at that repo: gs remote set-url origin https://gitstack.example/acme/web-archive.git\n" +
		" ! [remote rejected] feature -> feature (pre-receive hook declined)\n"
	d := Diagnose(stderr, "https://gitstack.example")
	if d == nil || d.Code != "unrelated_history" || d.Next != "gs remote set-url origin https://gitstack.example/acme/web-archive.git" {
		t.Fatalf("Diagnose = %+v", d)
	}
}
