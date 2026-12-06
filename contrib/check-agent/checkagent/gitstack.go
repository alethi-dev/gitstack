package checkagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// apiError is the checks API refusing a result.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("checks API answered %d %s: %s", e.Status, e.Code, e.Message)
}

// postResult reports res on d's target. A refusal for its limits (422)
// reports an error in its place, so the check never stays running; a
// network failure or a 5xx is tried again while ctx lasts.
func (a *Agent) postResult(ctx context.Context, d Delivery, res Result) error {
	err := a.post(ctx, d, res)
	if e, ok := err.(*apiError); ok && e.Status == http.StatusUnprocessableEntity && res.Outcome != OutcomeRunning && res.Outcome != OutcomeError {
		a.log.Warn("check-agent: the checks API refused a result", "request", d.Request, "check", res.Name, "err", err)
		return a.post(ctx, d, Result{Request: res.Request, Name: res.Name, ExternalID: res.ExternalID, Outcome: OutcomeError,
			Summary: "The result did not fit the checks API's limits."})
	}
	return err
}

// post sends res once, with retries for transient failures.
func (a *Agent) post(ctx context.Context, d Delivery, res Result) error {
	ns, name, _ := strings.Cut(d.Repo, "/")
	endpoint := a.cfg.GitStackURL + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) +
		"/commits/" + d.Target.SHA + "/checks"
	body, err := json.Marshal(res)
	if err != nil {
		return err
	}
	wait := time.Second
	for attempt := 1; ; attempt++ {
		err := a.postOnce(ctx, endpoint, body)
		e, refused := err.(*apiError)
		retry := err != nil && (!refused || e.Status >= 500)
		if !retry || attempt == 4 || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (a *Agent) postOnce(ctx context.Context, endpoint string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.BuilderToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "gitstack-check-agent")
	res, err := a.client.Do(req)
	if err != nil {
		// url.Error names the URL, which carries no secret: the token is
		// in a header.
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 8<<10))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	return &apiError{Status: res.StatusCode, Code: env.Error.Code, Message: capBytes(cleanLine(env.Error.Message), 300)}
}
