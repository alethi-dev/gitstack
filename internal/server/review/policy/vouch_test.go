package policy

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func vouchOf(t *testing.T, body string) File {
	t.Helper()
	f, err := FileFromBodies([]byte(body), nil, unlinkedRepo)
	if err != nil {
		t.Fatalf("FileFromBodies: %v", err)
	}
	return f
}

func TestVouchTable(t *testing.T) {
	both := []string{VouchIssues, VouchLanes}
	cases := []struct {
		name    string
		body    string
		has     bool
		want    Vouch
		invalid string // substring of VouchInvalid, "" for none
	}{
		{name: "no table", body: "[approvals]\nmin_lgtms = 1\n"},
		{name: "every key", has: true,
			body: "[vouch]\nrequire = [\"lanes\"]\nfile = \"docs/VOUCHED.td\"\nrequest = \"#1\"\ndenounce_from = [\"acme/shared-trust\"]\n",
			want: Vouch{Require: []string{VouchLanes}, RequireSet: true, File: "docs/VOUCHED.td", Request: "#1", DenounceFrom: []string{"acme/shared-trust"}}},
		{name: "require unset gates lanes only", has: true, body: "[vouch]\n", want: Vouch{Require: []string{VouchLanes}}},
		{name: "empty require gates neither", has: true, body: "[vouch]\nrequire = []\n", want: Vouch{Require: []string{}, RequireSet: true}},
		{name: "https request", has: true, body: "[vouch]\nrequire = [\"issues\"]\nrequest = \"https://example.com/ask\"\n",
			want: Vouch{Require: []string{VouchIssues}, RequireSet: true, Request: "https://example.com/ask"}},
		{name: "unknown key", has: true, body: "[vouch]\nrequire = [\"lanes\"]\nrequire_vouch = true\n", want: Vouch{Require: both}, invalid: "unknown key vouch.require_vouch"},
		{name: "unknown surface", has: true, body: "[vouch]\nrequire = [\"prs\"]\n", want: Vouch{Require: both}, invalid: `"prs" is not`},
		{name: "surface twice", has: true, body: "[vouch]\nrequire = [\"lanes\", \"lanes\"]\n", want: Vouch{Require: both}, invalid: "listed twice"},
		{name: "http request", has: true, body: "[vouch]\nrequest = \"http://example.com\"\n", want: Vouch{Require: both}, invalid: "vouch.request"},
		{name: "issue zero", has: true, body: "[vouch]\nrequest = \"#0\"\n", want: Vouch{Require: both}, invalid: "vouch.request"},
		{name: "gitstack issue", has: true, body: "[vouch]\nrequest = \"I12\"\n", want: Vouch{Require: []string{VouchLanes}, Request: "I12"}},
		{name: "a review is no issue", has: true, body: "[vouch]\nrequest = \"R12\"\n", want: Vouch{Require: both}, invalid: "vouch.request"},
		{name: "a word is no issue", has: true, body: "[vouch]\nrequest = \"ask us\"\n", want: Vouch{Require: both}, invalid: "vouch.request"},
		{name: "file outside the repo", has: true, body: "[vouch]\nfile = \"../VOUCHED.td\"\n", want: Vouch{Require: both}, invalid: "vouch.file"},
		{name: "bad denounce_from", has: true, body: "[vouch]\ndenounce_from = [\"acme\"]\n", want: Vouch{Require: both}, invalid: "vouch.denounce_from"},
		{name: "vouch not a table", has: true, body: "vouch = 1\n", want: Vouch{Require: both}, invalid: "vouch must be a table"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := vouchOf(t, tc.body)
			if f.HasVouch != tc.has {
				t.Fatalf("HasVouch = %v, want %v", f.HasVouch, tc.has)
			}
			if !reflect.DeepEqual(f.Vouch, tc.want) {
				t.Errorf("Vouch = %#v, want %#v", f.Vouch, tc.want)
			}
			switch {
			case tc.invalid == "" && f.VouchInvalid != nil:
				t.Errorf("VouchInvalid = %v, want nil", f.VouchInvalid)
			case tc.invalid != "" && (f.VouchInvalid == nil || !strings.Contains(f.VouchInvalid.Error(), tc.invalid)):
				t.Errorf("VouchInvalid = %v, want it to mention %q", f.VouchInvalid, tc.invalid)
			}
			// An invalid [vouch] table makes the whole file invalid, like
			// any other bad key.
			if tc.invalid != "" && f.Invalid == nil {
				t.Error("an invalid [vouch] table left policy.toml valid")
			}
		})
	}
}

// A mistake elsewhere drops every other rule, but never opens the gate.
func TestVouchSurvivesInvalidFile(t *testing.T) {
	f := vouchOf(t, "[approvals]\nmin_lgtms = 99\n\n[vouch]\nrequire = [\"lanes\"]\nrequest = \"#3\"\n")
	if f.Invalid == nil {
		t.Fatal("min_lgtms = 99 should make the file invalid")
	}
	if !f.HasVouch || f.VouchInvalid != nil || !f.Vouch.Requires(VouchLanes) || f.Vouch.Requires(VouchIssues) || f.Vouch.Request != "#3" {
		t.Fatalf("vouch from an invalid file = %+v (has %v, invalid %v); want the table as written", f.Vouch, f.HasVouch, f.VouchInvalid)
	}
}

// A file too broken to parse closes the gate when it has a [vouch]
// header, and gates nothing when it has none.
func TestVouchUnparseableFile(t *testing.T) {
	f := vouchOf(t, "[vouch]\nrequire = [\"lanes\"\n")
	if !f.HasVouch || f.VouchInvalid == nil || !f.Vouch.Requires(VouchIssues) || !f.Vouch.Requires(VouchLanes) {
		t.Fatalf("broken file with [vouch] = %+v (has %v, invalid %v); want both surfaces gated", f.Vouch, f.HasVouch, f.VouchInvalid)
	}
	if f = vouchOf(t, "[approvals\n"); f.HasVouch {
		t.Fatalf("broken file without [vouch] gated: %+v", f.Vouch)
	}
}

func TestVouchPaths(t *testing.T) {
	if got := (Vouch{}).Paths(); !reflect.DeepEqual(got, []string{"VOUCHED.td", ".github/VOUCHED.td"}) {
		t.Errorf("default paths = %v", got)
	}
	if got := (Vouch{File: "x/T.td"}).Paths(); !reflect.DeepEqual(got, []string{"x/T.td"}) {
		t.Errorf("file paths = %v", got)
	}
}

// The settings form rewrites policy.toml from what it read; [vouch] must
// come back as it was, and an invalid one as the closed gate.
func TestRenderKeepsVouch(t *testing.T) {
	for _, body := range []string{
		"[vouch]\nrequire = [\"issues\"]\nfile = \"docs/VOUCHED.td\"\nrequest = \"https://example.com/ask\"\ndenounce_from = [\"acme/a\", \"acme/b\"]\n",
		"[vouch]\nrequire = []\n",
		"[vouch]\n",
		"[vouch]\nrequire = [\"bogus\"]\n",
	} {
		src := vouchOf(t, body)
		v := src.Vouch
		out := Render(src.Approvals, nil, nil, Kept{Vouch: &v})
		back := vouchOf(t, string(out))
		if back.Invalid != nil || back.VouchInvalid != nil || !back.HasVouch {
			t.Fatalf("%q rendered to an unusable file:\n%s\n%v", body, out, back.Invalid)
		}
		if !reflect.DeepEqual(back.Vouch.Require, src.Vouch.Require) || back.Vouch.File != src.Vouch.File ||
			back.Vouch.Request != src.Vouch.Request || !reflect.DeepEqual(back.Vouch.DenounceFrom, src.Vouch.DenounceFrom) {
			t.Errorf("%q: rendered vouch = %+v, want %+v", body, back.Vouch, src.Vouch)
		}
	}
}

// The trust list [vouch] file names is owner-controlled in a lane wherever
// it is, beside the root one; one under .github is covered by the
// directory already.
func TestLaneOwnerControlledFiles(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       []string
	}{
		{"no policy", "", []string{VouchFile}},
		{"no [vouch]", "[approvals]\nmin_lgtms = 1\n", []string{VouchFile}},
		{"default places", "[vouch]\n", []string{VouchFile}},
		{"custom path", "[vouch]\nfile = \"trust/list.td\"\n", []string{VouchFile, "trust/list.td"}},
		{"root file", "[vouch]\nfile = \"VOUCHED.td\"\n", []string{VouchFile}},
		{"under .github", "[vouch]\nfile = \".github/trust.td\"\n", []string{VouchFile}},
		{"rest of the policy invalid", "[approvals]\nmin_lgtms = \"two\"\n\n[vouch]\nfile = \"trust/list.td\"\n", []string{VouchFile, "trust/list.td"}},
	} {
		var body []byte
		if tt.body != "" {
			body = []byte(tt.body)
		}
		if got := LaneOwnerControlledFiles(body); !slices.Equal(got, tt.want) {
			t.Errorf("%s: LaneOwnerControlledFiles = %q; want %q", tt.name, got, tt.want)
		}
	}
}

// A lane that edits the trust list at the path the base's [vouch] names
// needs an owner, as one editing the root list does; on an owner branch
// it is an ordinary file.
func TestReviewTouchesOwnersFileCustomVouchFile(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, PolicyPath, "[vouch]\nfile = \"trust/list.td\"\n")
	base := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, "trust/list.td", "alice\n")
	tip := revParse(t, bare, "refs/heads/main")
	ctx := context.Background()
	lane := refs.LaneStack("01HPABCDEFGHJKMNPQRSTVWXYZ", "feature").Key()
	for branch, want := range map[string]bool{"feature": false, lane: true} {
		rev := &store.Review{ReviewID: "R1", BaseBranch: "main", BranchName: branch,
			Patchsets: []store.Patchset{{Num: 1, BaseSHA: base, TipSHA: tip}}}
		if got, err := ReviewTouchesOwnersFile(ctx, bare, rev); err != nil || got != want {
			t.Errorf("%s: ReviewTouchesOwnersFile = %v, %v; want %v", branch, got, err, want)
		}
	}
}
