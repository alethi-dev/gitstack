// Package reporead reads a GitStack repo's content over the API, with no
// clone: files, folders, code search, symbols and references, history and
// compares. It backs the `gs repo cat|ls|search|symbols|refs|log|diff`
// commands, which agents use to look around a repo before (or instead of)
// cloning it.
package reporead

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// Client reads one repo, ns/name, as the signed-in user.
type Client struct {
	api       *reviewclient.Client
	cfg       *config.Config
	Namespace string
	Name      string
}

// New returns a Client for ns/name on cfg's server.
func New(cfg *config.Config, ns, name string) *Client {
	return &Client{api: reviewclient.New(cfg), cfg: cfg, Namespace: ns, Name: name}
}

// repoPath is the repo's API path, below /api/v1.
func (c *Client) repoPath() string {
	return "/repos/" + url.PathEscape(c.Namespace) + "/" + url.PathEscape(c.Name)
}

// escapePath escapes each segment of a slash-separated path.
func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// get GETs path (below the repo) with query and decodes the JSON answer.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.explain(c.api.Do(ctx, http.MethodGet, c.repoPath()+path, nil, out))
}

// Cat returns the bytes of the file at path in rev.
func (c *Client) Cat(ctx context.Context, rev, path string) ([]byte, error) {
	endpoint := strings.TrimRight(c.cfg.Server, "/") + "/api/v1" + c.repoPath() +
		"/blob/" + url.PathEscape(rev) + "/" + escapePath(path) + "?raw=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, c.cfg.Server, "GET blob")
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		return nil, c.explain(apiError(res.StatusCode, body))
	}
	return body, nil
}

// Ls lists the folder at path ("" for the root) in rev.
func (c *Client) Ls(ctx context.Context, rev, path string) (*Tree, error) {
	var out Tree
	err := c.get(ctx, "/tree/"+url.PathEscape(rev)+"/"+escapePath(path), nil, &out)
	return &out, err
}

// SearchOptions are a code search's parameters; see GET .../search.
type SearchOptions struct {
	Query         string
	Rev           string
	CaseSensitive bool
	WholeWord     bool
	Regex         bool
	Paths         []string
	Limit         int
}

// Search runs a code search.
func (c *Client) Search(ctx context.Context, o SearchOptions) (*SearchResult, error) {
	q := url.Values{"q": {o.Query}}
	setNonEmpty(q, "rev", o.Rev)
	setFlag(q, "case", o.CaseSensitive)
	setFlag(q, "word", o.WholeWord)
	setFlag(q, "regex", o.Regex)
	for _, p := range o.Paths {
		q.Add("paths", p)
	}
	setLimit(q, o.Limit)
	var out SearchResult
	err := c.get(ctx, "/search", q, &out)
	return &out, err
}

// Symbols finds declarations whose names match query.
func (c *Client) Symbols(ctx context.Context, query, rev string, limit int) (*Symbols, error) {
	q := url.Values{"q": {query}}
	setNonEmpty(q, "rev", rev)
	setLimit(q, limit)
	var out Symbols
	err := c.get(ctx, "/symbols", q, &out)
	return &out, err
}

// RefsOptions are a references lookup's parameters; see GET
// .../references.
type RefsOptions struct {
	Name string
	Rev  string
	// From is the file the name is used in, which ranks the answer and,
	// with Line, resolves the name there.
	From string
	Line int
}

// References finds where a name is defined and used.
func (c *Client) References(ctx context.Context, o RefsOptions) (*References, error) {
	q := url.Values{"name": {o.Name}}
	setNonEmpty(q, "rev", o.Rev)
	setNonEmpty(q, "path", o.From)
	if o.Line > 0 {
		q.Set("line", strconv.Itoa(o.Line))
	}
	var out References
	err := c.get(ctx, "/references", q, &out)
	return &out, err
}

// Log lists up to limit commits reachable from rev ("" for the default
// branch), newest first, only those touching path when it is set.
func (c *Client) Log(ctx context.Context, rev, path string, limit int) (*Log, error) {
	q := url.Values{}
	setNonEmpty(q, "rev", rev)
	setNonEmpty(q, "path", path)
	setLimit(q, limit)
	var out Log
	err := c.get(ctx, "/log", q, &out)
	return &out, err
}

// Compare diffs spec ("base...head" or "base..head"), one file when path
// is set, without patches when patches is false.
func (c *Client) Compare(ctx context.Context, spec, path string, patches bool) (*Compare, error) {
	q := url.Values{}
	setNonEmpty(q, "path", path)
	if !patches {
		q.Set("patch", "0")
	}
	var out Compare
	err := c.get(ctx, "/compare/"+escapePath(spec), q, &out)
	return &out, err
}

func setNonEmpty(q url.Values, k, v string) {
	if v != "" {
		q.Set(k, v)
	}
}

func setFlag(q url.Values, k string, on bool) {
	if on {
		q.Set(k, "1")
	}
}

func setLimit(q url.Values, n int) {
	if n > 0 {
		q.Set("limit", strconv.Itoa(n))
	}
}

// apiError builds the reviewclient error for a non-JSON request's failure,
// so explain treats both kinds of request alike.
func apiError(status int, body []byte) error {
	err := &reviewclient.APIError{Status: status, Body: string(body)}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if jerr := json.Unmarshal(body, &envelope); jerr == nil {
		err.Code, err.Message = envelope.Error.Code, envelope.Error.Message
	}
	return err
}

// Explain turns an API refusal into a message a person or agent can act
// on; other errors pass through. The result still unwraps to the
// *reviewclient.APIError, so callers can switch on its code.
func (c *Client) Explain(err error) error {
	return c.explain(err)
}

func (c *Client) explain(err error) error {
	var apiErr *reviewclient.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	repo := c.Namespace + "/" + c.Name
	switch {
	case apiErr.Status == http.StatusUnauthorized:
		return &explainedErr{"not signed in - run `gs login` first", apiErr}
	case apiErr.Code == "forbidden":
		return &explainedErr{fmt.Sprintf("you cannot write to %s; ask a repo owner for write access", repo), apiErr}
	case apiErr.Code == "not_found" || apiErr.Code == "repo_not_found":
		return &explainedErr{fmt.Sprintf("repository %s not found (or you cannot read it)", repo), apiErr}
	case apiErr.Status == http.StatusNotFound && apiErr.Code == "":
		// An older server without the route.
		return &explainedErr{fmt.Sprintf("%s: the server does not support this request; it may need upgrading", repo), apiErr}
	case apiErr.Message != "":
		return &explainedErr{fmt.Sprintf("%s: %s", repo, render.Safe(apiErr.Message)), apiErr}
	}
	return err
}

// explainedErr is an API refusal worded for the reader.
type explainedErr struct {
	msg string
	api *reviewclient.APIError
}

func (e *explainedErr) Error() string { return e.msg }
func (e *explainedErr) Unwrap() error { return e.api }
