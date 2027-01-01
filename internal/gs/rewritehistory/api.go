package rewritehistory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// The states of a Rewrite.
const (
	Verified  = "verified"
	Switched  = "switched"
	Done      = "done"
	Cancelled = "cancelled"
	Undoing   = "undoing"
	Undone    = "undone"
)

// Rewrite is one rewrite as the server reports it.
type Rewrite struct {
	ID        string          `json:"id"`
	State     string          `json:"state"`
	URL       string          `json:"url"`
	Report    Report          `json:"report"`
	CreatedAt time.Time       `json:"created_at"`
	CreatedBy string          `json:"created_by"`
	AppliedAt time.Time       `json:"applied_at"`
	AppliedBy string          `json:"applied_by"`
	UndoneAt  time.Time       `json:"undone_at"`
	UndoneBy  string          `json:"undone_by"`
	Steps     map[string]Step `json:"steps"`
}

// Step is one step of an applied rewrite.
type Step struct {
	DoneAt    time.Time `json:"done_at"`
	SkippedBy string    `json:"skipped_by"`
	Error     string    `json:"error"`
}

// Report is what a rewrite changes.
type Report struct {
	Commits        int    `json:"commits"`
	Rewritten      int    `json:"rewritten"`
	FirstRewritten string `json:"first_rewritten"`
	Files          []struct {
		Path    string `json:"path"`
		Commits int    `json:"commits"`
	} `json:"files"`
	FileCount int `json:"file_count"`
	Refs      []struct {
		Name      string `json:"name"`
		Old       string `json:"old"`
		New       string `json:"new"`
		SameFiles bool   `json:"same_files"`
	} `json:"refs"`
	Authors    int      `json:"authors"`
	Dates      int      `json:"dates"`
	Messages   int      `json:"messages"`
	Unsigned   int      `json:"unsigned"`
	Blocking   []string `json:"blocking"`
	LeftBehind []string `json:"left_behind"`
	Diffs      []struct {
		ReviewID string `json:"review_id"`
	} `json:"diffs"`
	Lost []struct {
		ReviewID string `json:"review_id"`
	} `json:"lost"`
	CommentCount int `json:"comment_count"`
	GitHub       *struct {
		Pulls        []int             `json:"pulls"`
		PullsUnknown int               `json:"pulls_unknown"`
		Repo         string            `json:"repo"`
		Branches     []string          `json:"branches"`
		Tags         []string          `json:"tags"`
		Ahead        []string          `json:"ahead"`
		Unknown      []string          `json:"unknown"`
		Rules        map[string]string `json:"rules"`
		Error        string            `json:"error"`
	} `json:"github"`
}

// List is a repo's rewrites, newest first.
type List struct {
	Rewrites []Rewrite `json:"rewrites"`
	// Deletes is whether the server ever deletes the files a rewrite
	// replaced.
	Deletes bool `json:"deletes"`
}

func apiPath(repo, rest string) string {
	ns, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/rewrites" + rest
}

// Fetch reads a repo's rewrites.
func Fetch(ctx context.Context, cfg *config.Config, repo string) (*List, error) {
	var out List
	return &out, explain(repo, reviewclient.New(cfg).Do(ctx, http.MethodGet, apiPath(repo, ""), nil, &out))
}

// Cancel discards a rewrite nobody has applied.
func Cancel(ctx context.Context, cfg *config.Config, repo, id string) error {
	return explain(repo, reviewclient.New(cfg).Do(ctx, http.MethodDelete, apiPath(repo, "/"+url.PathEscape(id)), nil, nil))
}

// Retry runs what is left of an applied rewrite now.
func Retry(ctx context.Context, cfg *config.Config, repo, id string) (*Rewrite, error) {
	var out Rewrite
	return &out, explain(repo, reviewclient.New(cfg).Do(ctx, http.MethodPost, apiPath(repo, "/"+url.PathEscape(id)+"/retry"), nil, &out))
}

// Submit uploads the clone at dir with its commit map ("" for the one git
// filter-repo left), and returns the server's check of it.
func Submit(ctx context.Context, cfg *config.Config, dir, commitMap string) (*Rewrite, error) {
	st, err := Load(dir)
	if err != nil {
		return nil, err
	}
	refs, err := history(ctx, dir)
	if err != nil {
		return nil, err
	}
	if commitMap == "" {
		commitMap = filepath.Join(dir, commitMapFile)
	}
	commits, err := os.Open(commitMap)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &clierr.Error{Code: "commit_map_missing", Msg: "there is no commit map at " + commitMap,
			Hint: "run git filter-repo here first, or name another tool's map with --commit-map <file>"}
	}
	if err != nil {
		return nil, err
	}
	defer commits.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	defer pr.Close()
	form := multipart.NewWriter(pw)
	go func() {
		// The server reads the parts in this order.
		_ = pw.CloseWithError(errors.Join(
			part(form, "refs", func(w io.Writer) error { return json.NewEncoder(w).Encode(st.Refs) }),
			part(form, "commit_map", func(w io.Writer) error { _, err := io.Copy(w, commits); return err }),
			part(form, "bundle", func(w io.Writer) error {
				return runTo(ctx, dir, names(refs), w, os.Stderr, "bundle", "create", "--quiet", "-", "--stdin")
			}),
			form.Close()))
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Server+"/api/v1"+apiPath(st.Repo, ""), pr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", form.FormDataContentType())
	// A server that refuses does so before the upload.
	req.Header.Set("Expect", "100-continue")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		_, outdated := errors.AsType[*gshttp.OutdatedError](err)
		_, git := errors.AsType[*exec.ExitError](err)
		if outdated || git || ctx.Err() != nil {
			return nil, err
		}
		return nil, lost(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, lost(err)
	}
	if res.StatusCode >= 400 {
		return nil, explain(st.Repo, apiError(res.StatusCode, raw))
	}
	var out Rewrite
	return &out, json.Unmarshal(raw, &out)
}

// waitFor is how long the server keeps a checked rewrite to be confirmed.
const waitFor = 7 * 24 * time.Hour

// Waiting refuses to start on a repo whose last rewrite waits to be
// confirmed: the server takes no other one until that is dropped.
func (l *List) Waiting(repo string) error {
	for _, rw := range l.Rewrites {
		if rw.State == Verified && time.Since(rw.CreatedAt) < waitFor {
			return &clierr.Error{Code: "rewrite_waiting", Msg: "a rewrite of " + repo + " waits to be confirmed at " + render.SafeLine(rw.URL),
				Hint: "confirm it there, or drop it: gs repo rewrite-history cancel " + repo}
		}
	}
	return nil
}

func part(form *multipart.Writer, name string, write func(io.Writer) error) error {
	w, err := form.CreateFormFile(name, name)
	if err != nil {
		return err
	}
	return write(w)
}

// lost is an upload whose answer never came. The server goes on checking
// one it has all of.
func lost(err error) error {
	return &clierr.Error{Code: "rewrite_answer_lost", Msg: "the connection ended before the server answered (" + err.Error() + "); if the upload finished, the server is still checking it",
		Hint: "gs repo rewrite-history status in a few minutes; if it lists nothing, submit again"}
}

func apiError(status int, raw []byte) error {
	e := &reviewclient.APIError{Status: status, Body: string(raw)}
	var refused struct {
		Error struct{ Code, Message string }
	}
	if json.Unmarshal(raw, &refused) == nil {
		e.Code, e.Message = refused.Error.Code, refused.Error.Message
	}
	return e
}

// hints is what to do about a refusal, by its code.
var hints = map[string]string{
	"refs_moved":      "gs repo rewrite-history prepare <repo> <new folder>, and rewrite that clone; gs repo archive <repo> first keeps it still",
	"commit_dropped":  "prepare a new clone, and run git filter-repo there with --prune-empty never",
	"rewrite_waiting": "gs repo rewrite-history status <repo> has its link; to drop it: gs repo rewrite-history cancel <repo>",
	"removed_content": "an owner can allow a removed file again in the repo's settings, under History rewrites",
	"not_found":       "check the repo's name; only its owners can rewrite its history",
}

// explain gives a refusal its message and what to do about it.
func explain(repo string, err error) error {
	api, ok := errors.AsType[*reviewclient.APIError](err)
	if ok && api.Status == http.StatusForbidden && api.Message == "" {
		return &clierr.Error{Code: api.Code, Msg: "only an owner of " + repo + " can rewrite its history", Hint: "ask one of its owners, or check who you are: gs whoami"}
	}
	if !ok || api.Message == "" || api.Status == http.StatusUnauthorized || clierr.IsTokenCode(api.Code) {
		return err
	}
	return &clierr.Error{Code: api.Code, Msg: render.Safe(api.Message), Hint: strings.ReplaceAll(hints[api.Code], "<repo>", repo)}
}
