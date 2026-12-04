package gitcallbacks

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// vouchFiles is every repo's base branch at one commit: path to file.
type vouchFiles map[string]string

func (f vouchFiles) ReadConfig(_ context.Context, _ gitserver.RepoID, _ string, paths []string) (gitserver.ConfigFiles, error) {
	out := gitserver.ConfigFiles{}
	for _, p := range paths {
		if b, ok := f[p]; ok {
			out[p] = []byte(b)
		}
	}
	return out, nil
}

func (f vouchFiles) ResolveRev(context.Context, gitserver.RepoID, string) (gitserver.ResolvedRev, error) {
	return gitserver.ResolvedRev{SHA: "tip", Branch: true}, nil
}

func (f vouchFiles) StatBlob(_ context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error) {
	b, ok := f[req.Path]
	if !ok {
		return gitserver.BlobInfo{}, gitserver.ErrPathNotFound
	}
	return gitserver.BlobInfo{BlobSHA: "blob:" + b, Size: int64(len(b))}, nil
}

func (f vouchFiles) OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	info, err := f.StatBlob(ctx, req)
	if err != nil {
		return info, nil, err
	}
	return info, io.NopCloser(strings.NewReader(f[req.Path])), nil
}

// A repo with [vouch] require = ["lanes"] takes lane pushes only from the
// accounts its trust list vouches for, refuses a denounced one, and never
// asks a writer. The refusal names the entry that would let them in.
func TestAuthorizePushVouchGate(t *testing.T) {
	cb := laneAccessFixture(t)
	files := vouchFiles{reviewpolicy.PolicyPath: "[vouch]\nrequire = [\"lanes\"]\nrequest = \"#1\"\n"}
	cb.d.Vouch = vouch.New(vouch.Config{Settings: files, Reads: files, PublicURL: "https://gitstack.sh"})
	push := func(pusher string, lane ...string) gitserver.Verdict {
		t.Helper()
		v, err := cb.AuthorizePush(context.Background(), lanePush("pub", pusher, lane...))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := push(laneContribULID, laneRefs(laneContribULID, "fix")...)
	want := "remote: error: vouch_required: alice/pub takes lane stacks only from vouched contributors.\n" +
		"remote: A maintainer can add gitstack:bob to .github/VOUCHED.td. Ask at https://gitstack.sh/alice/pub/issues/1\n"
	if v.Allow || v.Code != vouch.CodeRequired || v.Message != want {
		t.Fatalf("unvouched lane push = %+v; want %q", v, want)
	}
	if v := push(laneWriterULID, "refs/heads/main"); !v.Allow {
		t.Fatalf("writer push = %+v; a writer is never asked", v)
	}
	if v := push(laneWriterULID, laneRefs(laneContribULID, "fix")...); !v.Allow {
		t.Fatalf("writer pushing a contributor's lane = %+v", v)
	}
	files[".github/VOUCHED.td"] = "gitstack:bob\n"
	cb.d.Vouch = vouch.New(vouch.Config{Settings: files, Reads: files, PublicURL: "https://gitstack.sh"})
	if v := push(laneContribULID, laneRefs(laneContribULID, "fix")...); !v.Allow {
		t.Fatalf("vouched lane push = %+v", v)
	}
	files[".github/VOUCHED.td"] = "-gitstack:bob spam\n"
	cb.d.Vouch = vouch.New(vouch.Config{Settings: files, Reads: files, PublicURL: "https://gitstack.sh"})
	if v := push(laneContribULID, laneRefs(laneContribULID, "fix")...); v.Allow || v.Code != vouch.CodeDenounced {
		t.Fatalf("denounced lane push = %+v", v)
	}
	// The same gate holds for a stack change through the API.
	sv, err := cb.AuthorizeStack(context.Background(), repotest.RepoID("alice", "pub"), laneContribULID, refs.LaneStack(laneContribULID, "fix").Key())
	if err != nil || sv.Allow || sv.Code != vouch.CodeDenounced {
		t.Fatalf("denounced AuthorizeStack = %+v, %v", sv, err)
	}
}
