// Package remoteinfo implements `gs remote`, a diagnostic view of where the
// current worktree will push/fetch and whether the current branch exists on
// the remote server.
package remoteinfo

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

type Options struct {
	Workdir string
	Remote  string
	Out     io.Writer
}

type Status struct {
	Repo          string
	Remote        string
	FetchURL      string
	PushURL       string
	Branch        string
	Upstream      string
	LocalSHA      string
	LocalSubject  string
	RemoteSHA     string
	RemoteErr     string
	DefaultBranch string
	DefaultSHA    string
	DefaultErr    string
	Detached      bool
}

func Run(ctx context.Context, opts Options) error {
	st, err := Collect(ctx, opts)
	if err != nil {
		return err
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	_, err = io.WriteString(out, Render(st))
	return err
}

func Collect(ctx context.Context, opts Options) (Status, error) {
	remote := opts.Remote
	if remote == "" {
		remote = "origin"
	}
	st := Status{
		Repo:   repoutil.InferRepoFromOrigin(opts.Workdir),
		Remote: remote,
	}
	var err error
	st.FetchURL, err = gitOut(ctx, opts.Workdir, "remote", "get-url", remote)
	if err != nil {
		return st, fmt.Errorf("remote %q not found", remote)
	}
	if pushURL, perr := gitOut(ctx, opts.Workdir, "remote", "get-url", "--push", remote); perr == nil {
		st.PushURL = pushURL
	}
	if st.PushURL == "" {
		st.PushURL = st.FetchURL
	}
	if branch, berr := gitOut(ctx, opts.Workdir, "symbolic-ref", "--quiet", "--short", "HEAD"); berr == nil {
		st.Branch = branch
	} else {
		st.Detached = true
	}
	if upstream, uerr := gitOut(ctx, opts.Workdir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"); uerr == nil {
		st.Upstream = upstream
	}
	if sha, serr := gitOut(ctx, opts.Workdir, "rev-parse", "--verify", "HEAD^{commit}"); serr == nil {
		st.LocalSHA = sha
	}
	if subject, serr := gitOut(ctx, opts.Workdir, "log", "-1", "--format=%s"); serr == nil {
		st.LocalSubject = subject
	}
	if st.Branch != "" {
		if sha, rerr := remoteBranchSHA(ctx, opts.Workdir, remote, st.Branch); rerr == nil {
			st.RemoteSHA = sha
		} else {
			st.RemoteErr = rerr.Error()
		}
	}
	if def, sha, derr := remoteHEAD(ctx, opts.Workdir, remote); derr == nil {
		st.DefaultBranch = def
		st.DefaultSHA = sha
	} else {
		st.DefaultErr = derr.Error()
	}
	return st, nil
}

func Render(st Status) string {
	var sb strings.Builder
	writeLine(&sb, "repo", valueOr(st.Repo, "unknown"))
	writeLine(&sb, "remote", st.Remote)
	writeLine(&sb, "fetch", st.FetchURL)
	writeLine(&sb, "push", st.PushURL)
	if st.Detached {
		writeLine(&sb, "branch", "detached HEAD")
	} else {
		writeLine(&sb, "branch", valueOr(st.Branch, "unknown"))
	}
	writeLine(&sb, "upstream", valueOr(st.Upstream, "not set"))
	if st.LocalSHA != "" {
		writeLine(&sb, "local HEAD", shortSHA(st.LocalSHA)+" "+st.LocalSubject)
	}
	if st.Branch != "" {
		switch {
		case st.RemoteSHA != "":
			state := ""
			if st.LocalSHA != "" && st.RemoteSHA == st.LocalSHA {
				state = " (matches local HEAD)"
			} else if st.LocalSHA != "" {
				state = " (differs from local HEAD " + shortSHA(st.LocalSHA) + ")"
			}
			writeLine(&sb, "remote branch", st.Remote+"/"+st.Branch+" "+shortSHA(st.RemoteSHA)+state)
		case st.RemoteErr != "":
			writeLine(&sb, "remote branch", "missing or unavailable ("+st.RemoteErr+")")
		default:
			writeLine(&sb, "remote branch", "missing on "+st.Remote)
		}
	}
	if st.DefaultBranch != "" {
		writeLine(&sb, "remote HEAD", st.Remote+"/"+st.DefaultBranch+" "+shortSHA(st.DefaultSHA))
	} else if st.DefaultErr != "" {
		writeLine(&sb, "remote HEAD", "unavailable ("+st.DefaultErr+")")
	}
	if st.Branch != "" && st.RemoteSHA == "" && st.RemoteErr == "" {
		fmt.Fprintf(&sb, "next: gs push\n")
	}
	return sb.String()
}

func writeLine(sb *strings.Builder, key, value string) {
	fmt.Fprintf(sb, "%-13s %s\n", key+":", value)
}

func valueOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func remoteBranchSHA(ctx context.Context, workdir, remote, branch string) (string, error) {
	out, err := gitOut(ctx, workdir, "ls-remote", "--heads", remote, branch)
	if err != nil {
		return "", err
	}
	if out == "" {
		return "", nil
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

func remoteHEAD(ctx context.Context, workdir, remote string) (branch, sha string, err error) {
	out, err := gitOut(ctx, workdir, "ls-remote", "--symref", remote, "HEAD")
	if err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "ref:" && fields[2] == "HEAD" {
			branch = strings.TrimPrefix(fields[1], "refs/heads/")
			continue
		}
		if len(fields) == 2 && fields[1] == "HEAD" {
			sha = fields[0]
		}
	}
	return branch, sha, nil
}

func gitOut(ctx context.Context, workdir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workdir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("%s: %w", msg, err)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
