package socket

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// checkRemoved refuses a push that brings back a commit or file which a
// rewrite of the repo's history removed. It looks at every object the push
// sent, while they wait in quarantine, so a refused one never reaches the
// repo. env is the push's git environment, quarantine included; with no
// quarantine the push brings no objects. A repo that was never rewritten
// costs nothing: its store still has its own id.
func (s *server) checkRemoved(ctx context.Context, req Request, env map[string]string) *refusal {
	if env["GIT_OBJECT_DIRECTORY"] == "" || !repolock.Moved(repolock.Repo{ID: req.GitEnv[RepoIDEnv], Bare: req.RepoPath}) {
		return nil
	}
	sent, err := quarantined(ctx, req.RepoPath, env)
	if err == nil {
		err = store.CheckRemoved(ctx, s.reviewData(req), sent)
	}
	var removed *store.RemovedError
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &removed):
		log.ErrorContext(ctx, "pre-receive: check for removed objects", "repo", req.RepoPath, "err", err)
		return &refusal{code: "history_check", status: http.StatusServiceUnavailable,
			msg: "remote: error: checking the push against the repo's removed history failed; retry in a moment\n"}
	}
	repo, _ := s.repoID(req)
	on := removed.At.UTC().Format("2 Jan 2006")
	if len(removed.Commits) > 0 {
		return &refusal{code: "history_rewritten", msg: fmt.Sprintf(
			"remote: gs-history-rewritten: this push contains commits the owner removed\n"+
				"remote: from %s on %s.\nremote: next: gs sync   (needs gs 0.25.0 or newer)\n", repo, on)}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "remote: gs-file-removed: this push contains a file the owner removed\nremote: from %s on %s:\n", repo, on)
	for _, name := range pathsOf(ctx, req, env, removed.Files) {
		fmt.Fprintf(&b, "remote:   %s\n", name)
	}
	b.WriteString("remote: next: take it out of your commits, then push again. If it belongs in\n" +
		"remote: the repo, an owner can allow it:\n")
	fmt.Fprintf(&b, "remote:   %s%s\n", strings.TrimRight(s.cfg.PublicURL, "/"), gitserver.AllowFilesPath(repo, removed.Files))
	return &refusal{code: "file_removed", msg: b.String()}
}

// quarantined lists the objects in a push's quarantine and nothing else.
func quarantined(ctx context.Context, bare string, env map[string]string) ([]string, error) {
	only := maps.Clone(env)
	only["GIT_ALTERNATE_OBJECT_DIRECTORIES"] = ""
	out, err := gitCmd(ctx, bare, only, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objectname)").Output()
	if err != nil {
		return nil, fmt.Errorf("list the pushed objects: %w", err)
	}
	return strings.Fields(string(out)), nil
}

// pathsOf names files, blob ids the push sends, by a path each has in the
// pushed commits, and by its id where there is none to find. At most five.
func pathsOf(ctx context.Context, req Request, env map[string]string, files []string) []string {
	const most = gitserver.AllowFilesMax
	args := []string{"rev-list", "--objects"}
	for _, u := range req.Updates {
		if u.New != zeroSHA {
			args = append(args, u.New)
		}
	}
	names := map[string]string{}
	if out, err := gitCmd(ctx, req.RepoPath, env, append(args, "--not", "--all")...).Output(); err == nil {
		for line := range strings.Lines(string(out)) {
			if sha, path, ok := strings.Cut(strings.TrimSpace(line), " "); ok && slices.Contains(files, sha) {
				names[sha] = path
			}
		}
	}
	var out []string
	for _, sha := range files[:min(len(files), most)] {
		if name := names[sha]; name != "" {
			out = append(out, fmt.Sprintf("%q (%s)", name, sha))
		} else {
			out = append(out, sha)
		}
	}
	if n := len(files) - most; n > 0 {
		out = append(out, fmt.Sprintf("and %d more", n))
	}
	return out
}
