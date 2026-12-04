package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// AuthorLog implements gitserver.History. git log writes straight into w,
// so a whole history streams through without being held here.
func (s *Server) AuthorLog(ctx context.Context, req gitserver.AuthorLogRequest, w io.Writer) (gitserver.AuthorLogResult, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.AuthorLog")
	defer endSpan()
	var res gitserver.AuthorLogResult
	err := s.readStreaming(ctx, req.Repo, w, func(bare string, w io.Writer) error {
		var err error
		res, err = authorLogIn(ctx, bare, req, w)
		return err
	})
	return res, err
}

// authorLogIn is AuthorLog in the bare repo at bare.
func authorLogIn(ctx context.Context, bare string, req gitserver.AuthorLogRequest, w io.Writer) (gitserver.AuthorLogResult, error) {
	if req.Branch == "" {
		return gitserver.AuthorLogResult{}, nil
	}
	tip, err := resolveCommitRev(ctx, bare, refs.StackTipRef(req.Branch))
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return gitserver.AuthorLogResult{}, nil
	}
	if err != nil {
		return gitserver.AuthorLogResult{}, err
	}
	res := gitserver.AuthorLogResult{Tip: tip}
	since := req.Since
	if since == tip {
		return res, nil
	}
	if since != "" {
		// An id that is not a full hex id, or names no commit (a rewrite
		// dropped it and it was collected), cannot anchor the walk.
		ok := isHexID(since)
		if ok {
			ok, err = isAncestor(ctx, bare, since, tip)
			if err != nil {
				// merge-base fails on an unknown object: walk it all.
				ok = false
			}
		}
		if !ok {
			since = ""
		}
	}
	res.Rewalked = since == ""
	// --topo-order puts each commit before its parents, which the index
	// relies on to follow a rebase land's commits down from its tip.
	args := []string{"log", "--no-merges", "--topo-order", "--format=tformat:" + gitserver.AuthorLine, "--end-of-options", tip}
	if since != "" {
		args = append(args, "^"+since)
	}
	cmd := gitCommand(ctx, bare, args...)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &stderr
	if err := cmd.Run(); err != nil {
		return gitserver.AuthorLogResult{}, fmt.Errorf("log: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return res, nil
}

// isHexID reports whether s looks like a full commit id (SHA-1 or
// SHA-256).
func isHexID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
