package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// rewritesFile is in every build that can find a repo whose history was
// rewritten.
const rewritesFile = "internal/storage/refstore/stores.go"

// KnowsRewrites reports whether target's server can serve a repo whose
// history was rewritten, read from the clone.
func KnowsRewrites(ctx context.Context, repo Repo, target string) bool {
	_, err := repo.git(ctx, "cat-file", "-e", target+":"+rewritesFile)
	return err == nil
}

// RewrittenRepos asks the site whether any of its repos had its history
// rewritten. A build that does not know of rewrites has none.
func RewrittenRepos(ctx context.Context, client *http.Client, site string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(site, "/")+"/api/v1/health", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	res, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	var h struct {
		Version   string `json:"version"`
		Rewritten bool   `json:"rewritten_repos"`
		App       *struct {
			Ready bool `json:"ready"`
		} `json:"app"`
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if err := json.Unmarshal(body, &h); err != nil || h.Version == "" {
		return false, fmt.Errorf("the health check answered %d without a health report", res.StatusCode)
	}
	if h.App != nil && !h.App.Ready {
		return false, errors.New("its database is not ready")
	}
	return h.Rewritten, nil
}

// rewrittenRepos is RewrittenRepos with a client of its own; tests replace
// it, so none reaches the site.
var rewrittenRepos = func(ctx context.Context, site string) (bool, error) {
	return RewrittenRepos(ctx, &http.Client{Timeout: 15 * time.Second}, site)
}
