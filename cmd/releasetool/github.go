package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// GitHub lists a repo's releases through the REST API. The token is
// optional (the release repo is public); with one, the job's GITHUB_TOKEN
// lifts the anonymous rate limit of a shared runner address.
type GitHub struct {
	API   string // https://api.github.com, or GITHUB_API_URL
	Repo  string // owner/name
	Token string
	HTTP  *http.Client
}

// Release is a release: its tag, whether it is still a draft, and its
// assets.
type Release struct {
	Tag    string
	Draft  bool
	Assets []Asset
}

// Asset is a release asset; URL is its API URL.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

func (g *GitHub) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (g *GitHub) get(ctx context.Context, u, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "gitstack-releasetool")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	res, err := g.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, res.Status)
	}
	return body, nil
}

// Releases returns every published (non-draft) release, prereleases
// included: a version must be newer than all of them.
func (g *GitHub) Releases(ctx context.Context) ([]Release, error) {
	all, err := g.AllReleases(ctx)
	if err != nil {
		return nil, err
	}
	var out []Release
	for _, r := range all {
		if !r.Draft {
			out = append(out, r)
		}
	}
	return out, nil
}

// AllReleases returns every release, drafts included. GitHub lists drafts
// only to a token that can push to the repo.
func (g *GitHub) AllReleases(ctx context.Context) ([]Release, error) {
	var out []Release
	for page := 1; ; page++ {
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		u := fmt.Sprintf("%s/repos/%s/releases?%s", g.API, g.Repo, q.Encode())
		body, err := g.get(ctx, u, "application/vnd.github+json", 8<<20)
		if err != nil {
			return nil, err
		}
		var rels []struct {
			TagName string  `json:"tag_name"`
			Draft   bool    `json:"draft"`
			Assets  []Asset `json:"assets"`
		}
		if err := json.Unmarshal(body, &rels); err != nil {
			return nil, fmt.Errorf("GET %s: %w", u, err)
		}
		for _, r := range rels {
			out = append(out, Release{Tag: r.TagName, Draft: r.Draft, Assets: r.Assets})
		}
		if len(rels) < 100 {
			return out, nil
		}
	}
}

// Floors reads a release's floors from its compat.json asset, or returns
// nil when it has none (every release up to 0.10.x).
func (g *GitHub) Floors(ctx context.Context, rel Release) (*Floors, error) {
	name := compatAsset(rel.Tag)
	for _, a := range rel.Assets {
		if a.Name != name {
			continue
		}
		body, err := g.get(ctx, a.URL, "application/octet-stream", 1<<20)
		if err != nil {
			return nil, fmt.Errorf("%s of %s: %w", name, rel.Tag, err)
		}
		var f Floors
		if err := json.Unmarshal(body, &f); err != nil {
			return nil, fmt.Errorf("%s of %s: %w", name, rel.Tag, err)
		}
		return &f, nil
	}
	return nil, nil
}
