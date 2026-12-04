//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runGSStreams is runGS with stdout and stderr kept apart, for the --json
// contract: one document on stdout, human text and errors on stderr.
func runGSStreams(home, cwd string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command(binGS, args...)
	cmd.Dir = gsCwd(cwd)
	cmd.Env = append(os.Environ(), "HOME="+home)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// decodeOne parses s as exactly one JSON document.
func decodeOne(t *testing.T, s string, v any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	if err := dec.Decode(v); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, s)
	}
	if dec.More() {
		t.Fatalf("stdout holds more than one JSON document:\n%s", s)
	}
}

type pushDoc struct {
	Branch    string `json:"branch"`
	UpToDate  bool   `json:"up_to_date"`
	Patchsets []struct {
		ReviewID string `json:"review_id"`
		Num      int    `json:"num"`
		Kind     string `json:"kind"`
	} `json:"patchsets"`
}

type createDoc struct {
	SHA          string   `json:"sha"`
	ReviewID     string   `json:"review_id"`
	URL          string   `json:"url"`
	Position     int      `json:"position"`
	Description  string   `json:"description"`
	Push         *pushDoc `json:"push"`
	PushDeferred bool     `json:"push_deferred"`
}

type errorDoc struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

// TestCreateCommitPushJSONAndReviewURL drives the verbs an integration (a
// GUI, an agent harness) runs: each created review prints its URL alone on
// a line, --json prints one document on stdout, a no-op push says so, the
// first --description sets the stack's description and a later one keeps
// it, and a refusal under --json is the error envelope on stderr.
func TestCreateCommitPushJSONAndReviewURL(t *testing.T) {
	t.Parallel()
	repoQual, clone := newRepoAndClone(t)
	reviewURL := func(id string) string { return serverURL + "/" + repoQual + "/reviews/" + id }
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")

	// Human create, under --plain: the URL follows the created line, alone.
	commitNewFile(t, clone, "a.txt", "a\n", "a")
	out, errOut, err := runGSStreams(homeDir, clone, "--plain", "review", "create", "-t", "first", "--description", "Why this stack exists.")
	if err != nil {
		t.Fatalf("review create: %v\n%s%s", err, out, errOut)
	}
	lines := strings.Split(out, "\n")
	found := false
	for i, line := range lines {
		if strings.HasPrefix(line, "created R1 ") {
			found = i+1 < len(lines) && lines[i+1] == reviewURL("R1")
		}
	}
	if !found {
		t.Errorf("want %s alone on the line after 'created R1'; stdout:\n%s", reviewURL("R1"), out)
	}
	if !strings.Contains(out, "set stack description for feat") {
		t.Errorf("first --description was not set:\n%s", out)
	}
	var bm struct {
		Description string `json:"description"`
	}
	apiGet(t, aliceToken, "/repos/"+repoQual+"/branches/feat/manifest", nil, &bm)
	if bm.Description != "Why this stack exists." {
		t.Errorf("stack description = %q", bm.Description)
	}

	// review create --json: one document; human text on stderr; a second
	// description leaves the first alone. (gs commit would extend R1, so
	// the fixture commits with git to leave the commit uncovered.)
	writeFile(t, clone, "b.txt", "b\n")
	mustGitIn(t, clone, "add", "b.txt")
	mustGitIn(t, clone, "commit", "-q", "-m", "b")
	descFile := writeFile(t, t.TempDir(), "desc.md", "A different description.\n")
	out, errOut, err = runGSStreams(homeDir, clone, "review", "create", "--json", "-t", "second", "--description-file", descFile)
	if err != nil {
		t.Fatalf("review create --json: %v\n%s%s", err, out, errOut)
	}
	var created createDoc
	decodeOne(t, out, &created)
	if created.ReviewID != "R2" || created.URL != reviewURL("R2") || created.Position != 2 || created.Description != "kept" {
		t.Errorf("create doc = %+v", created)
	}
	if created.Push == nil || len(created.Push.Patchsets) == 0 || created.Push.Patchsets[len(created.Push.Patchsets)-1].ReviewID != "R2" {
		t.Errorf("create doc push = %+v; want R2's patchset", created.Push)
	}
	if !strings.Contains(errOut, "created R2") {
		t.Errorf("human progress should move to stderr under --json; stderr:\n%s", errOut)
	}
	apiGet(t, aliceToken, "/repos/"+repoQual+"/branches/feat/manifest", nil, &bm)
	if bm.Description != "Why this stack exists." {
		t.Errorf("a later --description replaced the stack's: %q", bm.Description)
	}

	// commit --review --json: the commit and the created review in one
	// document, with the push nested.
	writeFile(t, clone, "c.txt", "c\n")
	mustGitIn(t, clone, "add", "c.txt")
	out, errOut, err = runGSStreams(homeDir, clone, "--json", "commit", "-m", "c", "--review", "-t", "third")
	if err != nil {
		t.Fatalf("commit --review --json: %v\n%s%s", err, out, errOut)
	}
	var committed createDoc
	decodeOne(t, out, &committed)
	if committed.SHA != strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "HEAD")) || committed.ReviewID != "R3" ||
		committed.URL != reviewURL("R3") || committed.Push == nil || committed.Push.Branch != "feat" {
		t.Errorf("commit --review doc = %+v", committed)
	}

	// A push with nothing new: human and JSON both say up to date.
	out = mustGS(t, clone, "--plain", "push")
	if !strings.Contains(out, "branch feat already up to date") {
		t.Errorf("no-op push on a stack printed:\n%s", out)
	}
	out, errOut, err = runGSStreams(homeDir, clone, "push", "--json")
	if err != nil {
		t.Fatalf("push --json: %v\n%s%s", err, out, errOut)
	}
	var pushed pushDoc
	decodeOne(t, out, &pushed)
	if !pushed.UpToDate || pushed.Branch != "feat" || pushed.Patchsets == nil || len(pushed.Patchsets) != 0 {
		t.Errorf("no-op push doc = %+v (raw %s)", pushed, out)
	}

	// A plain commit names the review it extended; the push reports R3's
	// new patchset.
	writeFile(t, clone, "d.txt", "d\n")
	mustGitIn(t, clone, "add", "d.txt")
	out, errOut, err = runGSStreams(homeDir, clone, "commit", "--json", "-m", "d")
	if err != nil {
		t.Fatalf("commit --json: %v\n%s%s", err, out, errOut)
	}
	var plain map[string]any
	decodeOne(t, out, &plain)
	if plain["review_id"] != "R3" || plain["sha"] == "" || plain["url"] != nil {
		t.Errorf("plain commit doc = %v", plain)
	}
	out, errOut, err = runGSStreams(homeDir, clone, "push", "--json")
	if err != nil {
		t.Fatalf("push --json: %v\n%s%s", err, out, errOut)
	}
	decodeOne(t, out, &pushed)
	if pushed.UpToDate || len(pushed.Patchsets) != 1 || pushed.Patchsets[0].ReviewID != "R3" ||
		pushed.Patchsets[0].Num != 2 || pushed.Patchsets[0].Kind != "extended" {
		t.Errorf("extending push doc = %+v", pushed)
	}

	// A refusal under --json: nothing on stdout, the envelope on stderr.
	out, errOut, err = runGSStreams(homeDir, clone, "--json", "review", "create", "-t", "nothing")
	if err == nil {
		t.Fatalf("create with nothing uncovered succeeded:\n%s", out)
	}
	if out != "" {
		t.Errorf("stdout under a --json refusal = %q; want empty", out)
	}
	var refused errorDoc
	decodeOne(t, lastLine(errOut), &refused)
	if refused.Error.Code != "no_uncovered_commits" || refused.Error.Hint == "" || strings.Contains(refused.Error.Message, "next:") {
		t.Errorf("envelope = %+v", refused.Error)
	}
}

// TestWhoamiExitCodesAndJSON: signed out and rejected tokens exit
// non-zero, and --json prints who you are or the error envelope.
func TestWhoamiExitCodesAndJSON(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	out, errOut, err := runGSStreams(homeDir, cwd, "whoami", "--json")
	if err != nil {
		t.Fatalf("whoami --json: %v\n%s", err, errOut)
	}
	var me struct {
		Handle, ULID, Server, Profile string
	}
	decodeOne(t, out, &me)
	if me.Handle != "alice" || me.ULID == "" || me.Server != serverURL || me.Profile != "default" {
		t.Errorf("whoami doc = %+v", me)
	}

	empty := t.TempDir()
	out, _, err = runGSStreams(empty, cwd, "whoami")
	if err == nil {
		t.Fatalf("signed-out whoami exited 0:\n%s", out)
	}
	if out != "Not signed in.\n" {
		t.Errorf("signed-out stdout = %q", out)
	}
	out, errOut, err = runGSStreams(empty, cwd, "--json", "whoami")
	var env errorDoc
	if err == nil || out != "" {
		t.Errorf("signed-out --json: err %v, stdout %q", err, out)
	}
	decodeOne(t, lastLine(errOut), &env)
	if env.Error.Code != "not_signed_in" || env.Error.Hint != "gs login" {
		t.Errorf("signed-out envelope = %+v", env.Error)
	}

	rejected := t.TempDir()
	writeFile(t, filepath.Join(rejected, ".config", "gs"), "config.toml", "server = \""+serverURL+"\"\ntoken = \"not-a-token\"\n")
	out, errOut, err = runGSStreams(rejected, cwd, "whoami", "--json")
	if err == nil {
		t.Fatalf("whoami with a rejected token exited 0:\n%s", out)
	}
	decodeOne(t, lastLine(errOut), &env)
	if env.Error.Code != "token_rejected" {
		t.Errorf("rejected-token envelope = %+v", env.Error)
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}
