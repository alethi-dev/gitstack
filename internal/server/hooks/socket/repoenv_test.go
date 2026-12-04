package socket

import (
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// testRepoIDs maps a test bare repo's path to the repo it is (testBare).
var testRepoIDs sync.Map

// testBare is where the test repo ns/name lives under root, remembered so
// the hook calls a test makes against it carry the repo's RepoEnv, as the
// transport's receive-pack hands it to the real hooks.
func testBare(root, ns, name string) string {
	p := repotest.Path(root, ns, name)
	testRepoIDs.Store(p, repotest.RepoID(ns, name))
	return p
}

// withRepoEnv adds the RepoEnv of the repo at req.RepoPath to req, unless
// the test set it itself or the repo is not a testBare one.
func withRepoEnv(req Request) Request {
	v, ok := testRepoIDs.Load(req.RepoPath)
	if !ok {
		return req
	}
	env := maps.Clone(req.GitEnv)
	if env == nil {
		env = map[string]string{}
	}
	for _, kv := range RepoEnv(v.(gitserver.RepoID)) {
		k, val, _ := strings.Cut(kv, "=")
		if _, set := env[k]; !set {
			env[k] = val
		}
	}
	req.GitEnv = env
	return req
}

// pushTokens holds the push id a test's pre-receive call handed out, by
// repo and pushed manifest update, so the post-receive call for the same
// push carries the same id, as receive-pack hands one token to both hooks.
var pushTokens sync.Map

// withPushToken adds a push id (PushTokenEnv) to req, unless the test set
// one: a fresh one for a pre-receive call, and for a post-receive call the
// one its pre-receive got (a fresh one when there was none).
func withPushToken(t *testing.T, kind string, req Request) Request {
	t.Helper()
	if _, set := req.GitEnv[PushTokenEnv]; set {
		return req
	}
	key := req.RepoPath
	for _, u := range req.Updates {
		key += "|" + u.Ref + ":" + u.Old + ".." + u.New
	}
	var token string
	if v, ok := pushTokens.Load(key); ok && kind == "post-receive" {
		token = v.(string)
	} else {
		token = newPushToken(t)
		pushTokens.Store(key, token)
	}
	env := maps.Clone(req.GitEnv)
	if env == nil {
		env = map[string]string{}
	}
	env[PushTokenEnv] = token
	req.GitEnv = env
	return req
}
