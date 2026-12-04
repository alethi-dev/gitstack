package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// vouchTestFiles is a repo's base branch at one commit, path to file, for
// a vouch.Gate over no git.
type vouchTestFiles map[string]string

func (f vouchTestFiles) ReadConfig(_ context.Context, _ gitserver.RepoID, _ string, paths []string) (gitserver.ConfigFiles, error) {
	out := gitserver.ConfigFiles{}
	for _, p := range paths {
		if b, ok := f[p]; ok {
			out[p] = []byte(b)
		}
	}
	return out, nil
}

func (f vouchTestFiles) ResolveRev(context.Context, gitserver.RepoID, string) (gitserver.ResolvedRev, error) {
	return gitserver.ResolvedRev{SHA: "tip", Branch: true}, nil
}

func (f vouchTestFiles) StatBlob(_ context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error) {
	b, ok := f[req.Path]
	if !ok {
		return gitserver.BlobInfo{}, gitserver.ErrPathNotFound
	}
	return gitserver.BlobInfo{BlobSHA: "blob:" + b, Size: int64(len(b))}, nil
}

func (f vouchTestFiles) OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	info, err := f.StatBlob(ctx, req)
	if err != nil {
		return info, nil, err
	}
	return info, io.NopCloser(strings.NewReader(f[req.Path])), nil
}

// useVouchFiles points srv's gate at files.
func useVouchFiles(srv *Server, files vouchTestFiles) {
	srv.vouch = vouch.New(vouch.Config{Settings: files, Reads: files, Repos: srv.repos, PublicURL: "https://gitstack.sh"})
}

// An unvouched account may still comment, reply and LGTM (that is how it
// asks); a denounced one may do none of it. The owner is never asked.
func TestVouchDiscussionGate(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	files := vouchTestFiles{reviewpolicy.PolicyPath: "[vouch]\nrequire = [\"lanes\", \"issues\"]\n"}
	useVouchFiles(d.srv, files)
	tries := map[string]func(tok string) (int, string){
		"comment": func(tok string) (int, string) { return d.post(t, "/reviews/R2/submit", commentBody(newID(t)), tok) },
		"reply": func(tok string) (int, string) {
			return d.post(t, "/threads/"+reviewfixture.SiblingComment+"/reply?review_id=R2", `{"body":"me too"}`, tok)
		},
		"lgtm": func(tok string) (int, string) {
			return d.post(t, "/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, tok)
		},
	}
	for name, try := range tries {
		if status, code := try(eveToken); status != http.StatusOK {
			t.Errorf("%s by an unvouched user = %d %s; want 200", name, status, code)
		}
	}
	if c := d.view(t, "R2", eveToken).Capabilities; c.Denounced || !c.CanComment {
		t.Errorf("unvouched viewer: denounced %v, can_comment %v; want false, true", c.Denounced, c.CanComment)
	}
	files[".github/VOUCHED.td"] = "-gitstack:eve spam\n-github:alice\n"
	useVouchFiles(d.srv, files)
	// The page tells a denounced viewer before they type: no composer, no
	// LGTM.
	if c := d.view(t, "R2", eveToken).Capabilities; !c.Denounced || c.CanComment || c.CanLGTM {
		t.Errorf("denounced viewer: denounced %v, can_comment %v, can_lgtm %v; want true, false, false", c.Denounced, c.CanComment, c.CanLGTM)
	}
	for name, try := range tries {
		if status, code := try(eveToken); status != http.StatusForbidden || code != vouch.CodeDenounced {
			t.Errorf("%s by a denounced user = %d %s; want 403 %s", name, status, code, vouch.CodeDenounced)
		}
	}
	// alice owns the repo: a denounce of her GitHub login never stops her.
	if status, code := tries["comment"](aliceToken); status != http.StatusOK {
		t.Errorf("owner comment = %d %s; want 200", status, code)
	}
}
