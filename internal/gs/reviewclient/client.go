// Package reviewclient provides read-only HTTP helpers shared by gs status,
// gs stack, and gs review list.
//
// The name intentionally stays CLI-scoped; server-side review projections live
// under internal/server/review/projection.
package reviewclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

type Client struct {
	Cfg *config.Config
}

func New(cfg *config.Config) *Client { return &Client{Cfg: cfg} }

type APIError struct {
	Status  int
	Code    string
	Message string
	Body    string
}

// CodeReviewStorageUnavailable is the server's 503 while the database that
// holds a repo's review data cannot be reached. Code and branches are
// unaffected; reviews, comments and approvals cannot be read or written
// until it answers again.
const CodeReviewStorageUnavailable = "review_storage_unavailable"

// ReviewStorageUnavailableMsg is what gs says for CodeReviewStorageUnavailable,
// wherever it meets it.
const ReviewStorageUnavailableMsg = "the server's review storage is unavailable, so reviews cannot be read or changed right now; try again in a few minutes"

// CodeRepoArchived is the server's refusal of a write to an archived repo.
const CodeRepoArchived = "repo_archived"

func (e *APIError) Error() string {
	if e.Code == CodeReviewStorageUnavailable {
		return ReviewStorageUnavailableMsg
	}
	// A scoped token's refusal says what the token may do; the hint says
	// what to do instead.
	if clierr.IsTokenCode(e.Code) && e.Message != "" {
		msg, hint := clierr.TokenRefusal(e.Code, e.Message)
		return (&clierr.Error{Msg: render.SafeLine(msg), Hint: render.SafeLine(hint)}).Error()
	}
	// A revoked scoped token gets the plain 401 an unknown one does.
	if e.Status == http.StatusUnauthorized && (e.Code == "" || e.Code == "unauthorized") && config.IsScopedToken(os.Getenv(config.TokenEnv)) {
		msg, hint := clierr.TokenRejected()
		return (&clierr.Error{Msg: msg, Hint: hint}).Error()
	}
	// An archived repo refuses every write; the server's message names it.
	if e.Code == CodeRepoArchived && e.Message != "" {
		return render.SafeLine(e.Message) + " (an owner can run gs repo unarchive)"
	}
	return fmt.Sprintf("server returned %d: %s", e.Status, render.Safe(e.Body))
}

// ErrorCode implements clierr.Coder: the server's code, or one derived
// from the status.
func (e *APIError) ErrorCode() string { return clierr.APICode(e.Status, e.Code) }

// ReviewURL is a review's page on the web UI of server (a profile's server
// URL), for repo ("ns/name"): the route ui/server serves as
// /{ns}/{name}/reviews/{reviewId}.
func ReviewURL(server, repo, reviewID string) string {
	ns, name, _ := strings.Cut(repo, "/")
	return strings.TrimRight(server, "/") + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + url.PathEscape(reviewID)
}

func IsErrorCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Cfg.Server+"/api/v1"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Cfg.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return gshttp.WrapConnErr(err, c.Cfg.Server, method+" "+path)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 400 {
		apiErr := &APIError{
			Status: res.StatusCode,
			Body:   string(raw),
		}
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &envelope); err == nil {
			apiErr.Code = envelope.Error.Code
			apiErr.Message = envelope.Error.Message
		}
		return apiErr
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}
