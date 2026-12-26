package push

import (
	"strings"
	"testing"
)

func TestDiagnose(t *testing.T) {
	cases := []struct {
		name          string
		stderr        string
		wantMsg       string
		wantNext      string
		wantTransient bool
	}{
		{"non-fast-forward", "rejected (non-fast-forward)", "remote moved under you", "gs sync", false},
		{"stale info", "stale info", "force-with-lease rejected: remote ref changed", "gs sync", false},
		{"hook declined", "pre-receive hook declined", "server rejected the push", "", false},
		// A private repo past its trial: the hook's tagged line and the
		// transport 403's sentence both name the /buy link.
		{
			"trial ended: hook",
			"remote: gs-trial-ended: the 14-day trial of private repos in acme ended on November 25, 2026, so this repo is read-only.\n" +
				"remote: buy a plan at https://gitstack.sh/buy?ns=acme&reason=private_trial, or make the repo public\n" +
				"! [remote rejected] main -> main (pre-receive hook declined)\n",
			"push rejected: the trial of private repos for this namespace ended, so this repo is read-only",
			"buy a plan at https://gitstack.sh/buy?ns=acme&reason=private_trial, or make the repo public",
			false,
		},
		{
			"trial ended: transport 403",
			"remote: The 14-day trial of private repos in acme ended on November 25, 2026, so this repo is read-only.\n" +
				"remote: Buy a plan at https://gitstack.sh/buy?ns=acme&reason=private_trial, or make the repo public.\n" +
				"fatal: unable to access 'https://gitstack.sh/acme/x.git/': The requested URL returned error: 403\n",
			"push rejected: the trial of private repos for this namespace ended, so this repo is read-only",
			"buy a plan at https://gitstack.sh/buy?ns=acme&reason=private_trial, or make the repo public",
			false,
		},
		// gs push is atomic. These are the transcripts git
		// prints for it (captured by TestRejectedBranchLeavesServerManifestUntouched):
		// the manifest ref's "(atomic push failed)" / "atomic transaction
		// failed" lines carry no cause, so the branch's own reason decides.
		{
			"atomic: stale lease",
			"error: atomic push failed for ref refs/heads/feature. status: 7\n\n" +
				"fatal: the remote end hung up unexpectedly\n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [rejected]        refs/gitstack/push-staging/feature -> refs/gitstack/branches/feature/manifest (atomic push failed)\n" +
				" ! [rejected]        feature -> feature (stale info)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"force-with-lease rejected: remote ref changed",
			"gs sync",
			false,
		},
		{
			"atomic: another clone pushed (fetch first)",
			"error: atomic push failed for ref refs/heads/feature. status: 5\n\n" +
				"fatal: the remote end hung up unexpectedly\n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [rejected]        refs/gitstack/push-staging/feature -> refs/gitstack/branches/feature/manifest (atomic push failed)\n" +
				" ! [rejected]        feature -> feature (fetch first)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'\n" +
				"hint: Updates were rejected because the remote contains work that you do\n" +
				"hint: not have locally.",
			"remote moved under you",
			"gs sync",
			false,
		},
		{
			"atomic: branch moved during the push (server-side compare-and-swap)",
			"remote: error: cannot lock ref 'refs/heads/feature': is at 2ca5ca9912be8f511e302d0628e46397c98661c3 but expected 8a3067f89953c0a843bfc0670d91925ffdef8b90        \n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [remote rejected] refs/gitstack/push-staging/feature -> refs/gitstack/branches/feature/manifest (atomic transaction failed)\n" +
				" ! [remote rejected] feature -> feature (atomic transaction failed)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"remote moved under you",
			"gs sync",
			false,
		},
		{
			"server git without the atomic capability",
			"fatal: the receiving end does not support --atomic push\n" +
				"fatal: the remote end hung up unexpectedly",
			"needs a server git of 2.4 or later",
			"ask the server operator to upgrade git (or set receive.advertiseAtomic=true); nothing was pushed",
			false,
		},
		{
			"hook socket down",
			"remote: gitstack-server hook: socket: Post \"http://unix/hooks/pre-receive\": dial unix /tmp/gitstack.sock: connect: connection refused\n" +
				" ! [remote rejected] feature -> feature (pre-receive hook declined)",
			"gitstack hook socket unavailable",
			"gs push",
			true,
		},
		{
			"plan-readonly rejection via the pre-receive hook",
			"remote: gs-plan-readonly: this namespace is over its plan limits and is read-only.\n" +
				"remote: email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n" +
				" ! [remote rejected] feature -> feature (pre-receive hook declined)\n" +
				"error: failed to push some refs to 'https://gitstack.example/alice/demo.git'",
			"push rejected: this namespace is over its plan limits and is read-only",
			"email dev@alethi.dev to raise the limit, export repos (git clone --mirror), or delete repos to get under it",
			false,
		},
		{
			"plan-readonly rejection via the transport 403 (the normal git push path)",
			"remote: This namespace is over its plan limits and is read-only.\n" +
				"remote: To get writable again, email dev@alethi.dev to raise the limit, or export or delete repos to get under it.\n" +
				"fatal: unable to access 'https://gitstack.example/alice/demo.git/': The requested URL returned error: 403",
			"push rejected: this namespace is over its plan limits and is read-only",
			"email dev@alethi.dev to raise the limit, export repos (git clone --mirror), or delete repos to get under it",
			false,
		},
		// The refusal names WHICH quota was hit, so the transport 403 body
		// no longer contains the literal "over its plan limits".
		// These two carry NO machine tag, which is the transport shape a
		// real `git push` hits first, and they must still produce the
		// plan-readonly diagnosis rather than falling
		// through to the "failed to push some refs" catch-all.
		// The second uses a DELIBERATELY SYNTHETIC ending. Its job is to
		// prove the loose "over its plan " prefix match still fires on an
		// ending this binary does not produce: two real ones were already
		// retired (the repository-limit and member-limit wordings), and the
		// next wording change must not silently drop a push rejection into
		// the catch-all. Do not "correct" it to a real ending, or it stops
		// testing anything the storage case above does not already cover.
		{
			"plan-readonly transport 403 naming the storage quota",
			"remote: This namespace is over its plan storage quota and is read-only.\n" +
				"remote: Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over).\n" +
				"remote: To get writable again, email dev@alethi.dev to raise the limit, or export or delete repos to get under it.\n" +
				"fatal: unable to access 'https://gitstack.example/alice/demo.git/': The requested URL returned error: 403",
			"push rejected: this namespace is over its plan limits and is read-only",
			"email dev@alethi.dev to raise the limit, export repos (git clone --mirror), or delete repos to get under it",
			false,
		},
		{
			"plan-readonly transport 403 with an ending this binary never emits",
			"remote: This namespace is over its plan widget allowance and is read-only.\n" +
				"remote: Widgets: 7 of 5 (2 over).\n" +
				"remote: To get writable again, email dev@alethi.dev to raise the limit, or export or delete repos to get under it.\n" +
				"fatal: unable to access 'https://gitstack.example/alice/demo.git/': The requested URL returned error: 403",
			"push rejected: this namespace is over its plan limits and is read-only",
			"email dev@alethi.dev to raise the limit, export repos (git clone --mirror), or delete repos to get under it",
			false,
		},
		// The pre-receive shape also names the limit now. It matches on the
		// machine tag either way, but pinning it keeps the two shapes honest.
		{
			"plan-readonly pre-receive hook naming the storage quota",
			"remote: gs-plan-readonly: this namespace is over its plan storage quota and is read-only.\n" +
				"remote: Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over).\n" +
				"remote: email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n" +
				" ! [remote rejected] feature -> feature (pre-receive hook declined)\n" +
				"error: failed to push some refs to 'https://gitstack.example/alice/demo.git'",
			"push rejected: this namespace is over its plan limits and is read-only",
			"email dev@alethi.dev to raise the limit, export repos (git clone --mirror), or delete repos to get under it",
			false,
		},
		{
			"hook declined with remote detail",
			"remote: refusing direct push to refs/heads/main: use gs submit\n" +
				" ! [remote rejected] main -> main (pre-receive hook declined)\n" +
				"error: failed to push some refs to 'http://127.0.0.1:18481/alice/demo.git'",
			"server rejected the push:\n  refusing direct push to refs/heads/main: use gs submit\n  ! [remote rejected] main -> main (pre-receive hook declined)\n  error: failed to push some refs to 'http://127.0.0.1:18481/alice/demo.git'",
			"",
			false,
		},
		// The catch-all no longer suggests gs sync: nothing a sync repairs
		// was recognised, and clients once looped on that hint. The remote:
		// and error: lines are shown under the message.
		{
			"catchall failed to push",
			"failed to push some refs to origin",
			"the server refused the push for a reason gs does not recognise; do not retry blindly",
			"read the saved transcript (.gitstack/push-rejected.json) before pushing again",
			false,
		},
		{
			"catchall shows the server's lines",
			"remote: something this gs has never seen        \n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [remote rejected] feature -> feature (some new reason)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"server rejected the push:\n  something this gs has never seen\n  ! [remote rejected] feature -> feature (some new reason)\n  error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"read the saved transcript (.gitstack/push-rejected.json) before pushing again",
			false,
		},
		// A real transcript: a ref on the server points at an object it
		// does not have (a dangling patchset pin from a killed push), so
		// receive-pack's connectivity check refuses every push to the repo.
		// A fresh clone pushing a brand-new branch saw exactly this. gs sync
		// cannot fix it and retrying made it worse; the diagnosis must say so
		// and name the dangling refs.
		{
			"dangling ref on the server",
			"remote: fatal: bad object refs/gitstack/reviews/R753/patchsets/2        \n" +
				"remote: error: refs/gitstack/reviews/R753/patchsets/2 does not point to a valid object!        \n" +
				"remote: error: refs/gitstack/reviews/R754/patchsets/4 does not point to a valid object!        \n" +
				"To https://gitstack.sh/alethi-dev/gitstack.git\n" +
				" ! [remote rejected]   fix-git-option-hygiene-v2 -> fix-git-option-hygiene-v2 (missing necessary objects)\n" +
				"error: failed to push some refs to 'https://gitstack.sh/alethi-dev/gitstack.git'",
			"refs/gitstack/reviews/R754/patchsets/4 does not point to a valid object!\n  ! [remote rejected]   fix-git-option-hygiene-v2 -> fix-git-option-hygiene-v2 (missing necessary objects)",
			"do not retry; the server repairs this on the next push attempt once it runs a fixed version, otherwise an operator runs gsadmin repo review-audit and prune-invalid-reviews on the repository",
			false,
		},
		{
			"dangling ref names the condition",
			"remote: error: refs/gitstack/reviews/R753/patchsets/2 does not point to a valid object!\n" +
				" ! [remote rejected] feature -> feature (missing necessary objects)",
			"dangling patchset pin left by a killed push",
			"do not retry; the server repairs this on the next push attempt once it runs a fixed version, otherwise an operator runs gsadmin repo review-audit and prune-invalid-reviews on the repository",
			false,
		},
		// The storage core's compare-and-swap: another push moved the branch
		// after this clone fetched, and pre-receive refused the whole push.
		// gs sync takes the new tip; the lines name where each ref is.
		{
			"ref moved since the fetch (the core's compare-and-swap)",
			"remote: error: refs/heads/feature moved since you fetched: it is at 2222222222222222222222222222222222222222, your push expected 1111111111111111111111111111111111111111        \n" +
				"remote: error: fetch (gs sync) and push again        \n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [remote rejected] feature -> feature (pre-receive hook declined)\n" +
				" ! [remote rejected] refs/gitstack/push-staging/feature -> refs/gitstack/branches/feature/manifest (atomic push failed)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"error: refs/heads/feature moved since you fetched: it is at 2222222222222222222222222222222222222222, your push expected 1111111111111111111111111111111111111111\n  error: fetch (gs sync) and push again",
			"gs sync",
			false,
		},
		// A manifest row naming a review that landed or was abandoned on
		// the server: gs sync drops it. Without a hint the post-carve push
		// pointed at gs push, which the server refuses the same way.
		{
			"landed review in the manifest",
			"remote: remote: error: review R1716 is landed; run 'gs sync' to update your local stack, then retry the push        \n" +
				" ! [remote rejected]   refs/gitstack/push-staging/feat -> refs/gitstack/branches/feat/manifest (pre-receive hook declined)\n" +
				" ! [remote rejected]   feat -> feat (pre-receive hook declined)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"review R1716 is landed",
			"gs sync",
			false,
		},
		// The review storage outage, as a sandbox with its review database
		// down printed it: a retry, never a latch that sends gs sync.
		{
			"review storage unavailable",
			"remote: error: review storage is unavailable, try again        \n" +
				"To https://127.0.0.1:23736/dev/sandbox.git\n" +
				" ! [remote rejected] refs/gitstack/push-staging/feature -> refs/gitstack/branches/feature/manifest (pre-receive hook declined)\n" +
				" ! [remote rejected] feature -> feature (pre-receive hook declined)\n" +
				"error: failed to push some refs to 'https://127.0.0.1:23736/dev/sandbox.git'",
			"the server's review storage is unavailable, so it refused the push; nothing was pushed",
			"gs push   (try again in a few minutes)",
			true,
		},
		// receive.fsckObjects refusals. The trailing spaces on the remote:
		// lines are what receive-pack really emits (sideband padding). The
		// [remote rejected] reason is "unpacker error" in both shapes; only
		// the "remote unpack failed" line names unpack-objects (small push,
		// under receive.unpackLimit) or index-pack (over it).
		{
			"fsck refusal on receive (unpack-objects path)",
			"remote: error: object abb60b4ea0398d66719e790e3197def517eb9380: gitmodulesSymlink: .gitmodules is a symbolic link        \n" +
				"remote: fatal: fsck error in packed object        \n" +
				"error: remote unpack failed: unpack-objects abnormal exit\n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [remote rejected] feature -> feature (unpacker error)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"server rejected the push:\n  error: object abb60b4ea0398d66719e790e3197def517eb9380: gitmodulesSymlink: .gitmodules is a symbolic link\n  fatal: fsck error in packed object",
			"the pushed history carries an object git refuses; rewrite that commit locally (gs amend), then gs push",
			false,
		},
		{
			"fsck refusal on receive (index-pack path, over unpackLimit)",
			"remote: error: object abb60b4ea0398d66719e790e3197def517eb9380: gitmodulesSymlink: .gitmodules is a symbolic link        \n" +
				"remote: fatal: fsck error in packed object        \n" +
				"error: remote unpack failed: index-pack abnormal exit\n" +
				"To http://localhost:8080/alice/demo.git\n" +
				" ! [remote rejected] feature -> feature (unpacker error)\n" +
				"error: failed to push some refs to 'http://localhost:8080/alice/demo.git'",
			"server rejected the push:\n  error: object abb60b4ea0398d66719e790e3197def517eb9380: gitmodulesSymlink: .gitmodules is a symbolic link\n  fatal: fsck error in packed object",
			"the pushed history carries an object git refuses; rewrite that commit locally (gs amend), then gs push",
			false,
		},
		{
			"http 502 mid-push (proxy restart)",
			"error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502\n" +
				"send-pack: unexpected disconnect while reading sideband packet\n" +
				"fatal: the remote end hung up unexpectedly",
			"server returned a transient error (HTTP 502)",
			"gs push",
			true,
		},
		{
			"http 502 old git/curl shape",
			"error: RPC failed; result=22, HTTP code = 502\n" +
				"fatal: the remote end hung up unexpectedly",
			"server returned a transient error (HTTP 502)",
			"gs push",
			true,
		},
		{
			"http 503 via unable-to-access",
			"fatal: unable to access 'http://localhost:8080/alice/demo.git/': The requested URL returned error: 503",
			"server returned a transient error (HTTP 503)",
			"gs push",
			true,
		},
		{
			"http 404 is not transient",
			"fatal: unable to access 'http://localhost:8080/alice/demo.git/': The requested URL returned error: 404",
			"",
			"",
			false,
		},
		{"unknown", "permission denied", "", "", false},
		{
			"server down (connection refused)",
			"fatal: unable to access 'http://localhost:8080/alice/demo.git/': Failed to connect to localhost port 8080 after 0 ms: Couldn't connect to server",
			"is the gitstack server running?",
			"gs status --remote",
			true,
		},
		{
			"sandbox dial denied",
			"fatal: unable to access 'http://localhost:8080/alice/demo.git/': connect: operation not permitted",
			"sandbox or firewall",
			"gs status --remote",
			true,
		},
		{
			"dns failure",
			"fatal: unable to access 'http://gs.example.com/alice/demo.git/': Could not resolve host: gs.example.com",
			"hostname",
			"gs status --remote",
			true,
		},
		{
			"connect timeout",
			"fatal: unable to access 'http://10.0.0.1:8080/alice/demo.git/': Failed to connect to 10.0.0.1 port 8080 after 30001 ms: Connection timed out",
			"timed out",
			"gs status --remote",
			true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Diagnose(c.stderr, "http://localhost:8080")
			if c.wantMsg == "" {
				if d != nil {
					t.Fatalf("expected no diagnosis; got %+v", d)
				}
				return
			}
			if d == nil {
				t.Fatalf("expected diagnosis %q; got nil", c.wantMsg)
			}
			if !strings.Contains(d.Msg, c.wantMsg) {
				t.Fatalf("Msg = %q; want substring %q", d.Msg, c.wantMsg)
			}
			if d.Next != c.wantNext {
				t.Fatalf("Next = %q; want %q", d.Next, c.wantNext)
			}
			if d.Transient != c.wantTransient {
				t.Fatalf("Transient = %v; want %v", d.Transient, c.wantTransient)
			}
			// Connection-level diagnoses must name the server and keep the
			// underlying git error visible.
			if c.wantNext == "gs status --remote" {
				if !strings.Contains(d.Msg, "http://localhost:8080") {
					t.Fatalf("Msg = %q; want it to name the server", d.Msg)
				}
				if !strings.Contains(d.Msg, "unable to access") {
					t.Fatalf("Msg = %q; want the underlying git line", d.Msg)
				}
			}
		})
	}
}

// The core's refusal of a push whose ref moved since the fetch is a remote
// move, the code --json reports and the latch a later gs verb reads, and
// it says nothing was pushed.
func TestDiagnoseRefMovedSinceFetch(t *testing.T) {
	d := Diagnose("remote: error: refs/heads/main moved since you fetched: it is at aaaa, your push expected it absent\n"+
		"remote: error: fetch (gs sync) and push again\n"+
		" ! [remote rejected] main -> main (pre-receive hook declined)\n"+
		"error: failed to push some refs to 'https://gitstack.sh/alice/demo.git'", "https://gitstack.sh")
	if d == nil || d.Code != "remote_moved" || d.Next != "gs sync" || d.Transient {
		t.Fatalf("diagnosis %+v: want remote_moved, gs sync, not transient", d)
	}
	if !strings.Contains(d.Msg, "refs/heads/main moved since you fetched: it is at aaaa") || !strings.Contains(d.Msg, "nothing was pushed") {
		t.Fatalf("Msg = %q", d.Msg)
	}
}

// TestDiagnoseScopedToken covers a push refused for a scoped token: the
// pre-receive hook's gs-token-scope: line, and the transport's 403 for a
// token that may only read, or one that is unknown or revoked.
func TestDiagnoseScopedToken(t *testing.T) {
	cases := []struct {
		name, stderr, wantMsg, wantNext, wantCode string
	}{
		{
			"another branch",
			"remote: gs-token-scope: this token may push only sync-upstream on alice/dotfiles, not feature\n" +
				" ! [remote rejected] feature -> feature (pre-receive hook declined)\n" +
				"error: failed to push some refs to 'https://gitstack.sh/alice/dotfiles.git'\n",
			"push rejected: this token may push only sync-upstream on alice/dotfiles, not feature",
			"push sync-upstream, or make a token that allows feature: gs token create --repo alice/dotfiles --push feature --name <name>",
			"token_scope",
		},
		{
			"base branch",
			"remote: gs-token-scope: this token may push only sync-* on alice/dotfiles, not main (the base branch, which changes only through a land)\n" +
				" ! [remote rejected] main -> main (pre-receive hook declined)\n",
			"push rejected: this token may push only sync-* on alice/dotfiles, not main (the base branch, which changes only through a land)",
			"push a branch the token allows and open a review; a person lands it into the base branch",
			"token_scope",
		},
		{
			"a tag",
			"remote: gs-token-scope: this token may push only sync-upstream on alice/dotfiles, not refs/tags/v1\n",
			"push rejected: this token may push only sync-upstream on alice/dotfiles, not refs/tags/v1",
			"push sync-upstream; a token pushes branches only",
			"token_scope",
		},
		{
			"revoked",
			"remote: gs-token-scope: this token was revoked\n",
			"push rejected: this token was revoked",
			"make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN",
			"token_scope",
		},
		{
			"expired",
			"remote: gs-token-scope: this token expired on 2027-03-24\n",
			"push rejected: this token expired on 2027-03-24",
			"make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN",
			"token_expired",
		},
		{
			"read only: transport 403",
			"remote: gs-token-scope: this token may only read alice/dotfiles; it cannot push.\n" +
				"fatal: unable to access 'https://gitstack.sh/alice/dotfiles.git/': The requested URL returned error: 403\n",
			"push rejected: this token may only read alice/dotfiles; it cannot push.",
			"make a token that may push: gs token create --repo alice/dotfiles --push <branch> --name <name>",
			"token_scope",
		},
		{
			"unknown or revoked: transport 403",
			"remote: gs-token-scope: this token is not valid: it was revoked, or it does not exist\n" +
				"fatal: unable to access 'https://gitstack.sh/alice/dotfiles.git/': The requested URL returned error: 403\n",
			"push rejected: this token is not valid: it was revoked, or it does not exist",
			"make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN",
			"token_scope",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Diagnose(tc.stderr, "")
			if d == nil {
				t.Fatal("Diagnose = nil")
			}
			if d.Msg != tc.wantMsg || d.Next != tc.wantNext || d.Code != tc.wantCode || !d.Transient {
				t.Errorf("Diagnose = %+v\nwant msg %q\n     next %q\n     code %q, transient", *d, tc.wantMsg, tc.wantNext, tc.wantCode)
			}
		})
	}
}
