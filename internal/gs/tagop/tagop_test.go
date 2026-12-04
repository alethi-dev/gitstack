package tagop

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

// With no terminal, a tag that needs a message (here because the clone's
// config signs every tag) and has none is refused with the -m fix, and no
// tag is left behind.
func TestCreateNeedsMessageWithoutTerminal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "tag.gpgSign", "true"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgSign=false", "commit", "-q", "--allow-empty", "-m", "c1"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, o := range []CreateOpts{
		{Workdir: dir, Name: "v1"},
		{Workdir: dir, Name: "v1", Annotate: true},
	} {
		_, err := Create(ctx, o)
		var r *repostate.Recovery
		if !errors.As(err, &r) || r.Code != "tag_message_required" || !strings.Contains(r.Next, `-m "<message>"`) {
			t.Fatalf("%+v: got %#v; want tag_message_required with the -m fix", o, err)
		}
	}
	if out, _ := exec.Command("git", "-C", dir, "tag", "-l").Output(); len(out) != 0 {
		t.Fatalf("a refused tag was left behind: %q", out)
	}
}

// The server's tag refusals come back as their code, the server's own
// words and the fix to run.
func TestRefusalNamesTheFix(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		out, code, next string
	}{
		{"remote: remote: error: tag_unlanded: tag v1 points at abc, which has not landed on main or on a branch with no open stack;        \nremote: remote: a commit in an open review changes on the next restack.        \n", "tag_unlanded", "gs tag v1 origin/main"},
		{"remote: error: tag_exists: tag v1 already exists at abc, and tags never move\n", "tag_exists", "gs tag -d v1"},
		{"To https://example.com/a/b.git\n !\trefs/tags/v1:refs/tags/v1\t[rejected] (already exists)\nDone\n", "tag_exists", "gs tag -d v1"},
		{"remote: error: tag_delete_owner: deleting a tag (v1) needs owner access on a/b\n", "tag_delete_owner", "repo owner"},
		{"remote: refusing update to refs/tags/v1 - only refs/heads/*, refs/lanes/<you>/* and their manifests are permitted\n", "tags_unsupported", ""},
	}
	for _, c := range cases {
		err := refusal(ctx, t.TempDir(), "v1", c.out, errors.New("exit status 1"))
		var r *repostate.Recovery
		if !errors.As(err, &r) || r.Code != c.code || !strings.Contains(r.Next, c.next) {
			t.Errorf("%q: got %#v; want code %s, next containing %q", c.out, err, c.code, c.next)
			continue
		}
		if strings.Contains(r.Msg, "remote:") || strings.Contains(r.Msg, c.code+":") || strings.Contains(r.Msg, "  \n") {
			t.Errorf("%s: message keeps git's prefixes: %q", c.code, r.Msg)
		}
	}
}
