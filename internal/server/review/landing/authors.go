package landing

import (
	"context"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// sliceAuthorship is a squash of ps's slice authored as its first
// commit's author, with msg (the review's default squash message when
// empty) gaining a Co-authored-by trailer for each other author in it.
func sliceAuthorship(ctx context.Context, bare string, rev *store.Review, ps *store.Patchset, msg string, opts gitcmd.CommitOptions) (string, gitcmd.CommitOptions, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "log", "--reverse", "--format=%an%x00%ae",
		ps.BaseSHA+".."+ps.TipSHA).Output()
	if err != nil {
		return msg, opts, fmt.Errorf("read the slice's authors: %w", err)
	}
	type ident struct{ name, email string }
	var authors []ident
	for line := range strings.Lines(string(out)) {
		name, email, ok := strings.Cut(strings.TrimRight(line, "\n"), "\x00")
		if !ok || email == "" {
			continue
		}
		seen := false
		for _, a := range authors {
			seen = seen || strings.EqualFold(a.email, email)
		}
		if !seen {
			authors = append(authors, ident{name, email})
		}
	}
	if len(authors) == 0 {
		return msg, opts, nil
	}
	opts.Identity.AuthorName, opts.Identity.AuthorEmail = authors[0].name, authors[0].email
	if len(authors) == 1 {
		return msg, opts, nil
	}
	if msg == "" {
		msg = DefaultSquashMessage(ctx, bare, rev)
	}
	msg = strings.TrimRight(msg, " \t\r\n")
	var trailers []string
	for _, a := range authors[1:] {
		trailers = append(trailers, "Co-authored-by: "+a.name+" <"+a.email+">")
	}
	sep := "\n\n"
	if paras := strings.Split(msg, "\n\n"); len(paras) > 1 && isTrailerBlock(paras[len(paras)-1]) {
		sep = "\n"
	}
	return msg + sep + strings.Join(trailers, "\n"), opts, nil
}
