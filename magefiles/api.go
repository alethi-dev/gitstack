//go:build mage

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/pkg/errors"
)

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newAPIClient(baseURL, token string) apiClient {
	return apiClient{baseURL: baseURL, token: token, http: &http.Client{Timeout: 30 * time.Second}}
}

func (c apiClient) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, errors.Wrap(err, "marshal body")
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.Wrapf(err, "%s %s", method, path)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return nil, errors.Errorf("%s %s: %s: %s", method, path, resp.Status, string(out))
	}
	return out, nil
}

func (c apiClient) me(ctx context.Context) (string, error) {
	out, err := c.do(ctx, http.MethodGet, "/api/v1/me", nil)
	if err != nil {
		return "", err
	}
	var v struct {
		ULID string `json:"ulid"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return "", errors.Wrap(err, "decode /me")
	}
	return v.ULID, nil
}

func (c apiClient) setVisibility(ctx context.Context, ns, repo, vis string) error {
	_, err := c.do(ctx, http.MethodPatch,
		fmt.Sprintf("/api/v1/repos/%s/%s", ns, repo),
		map[string]string{"visibility": vis})
	return err
}

func (c apiClient) addReviewer(ctx context.Context, ns, repo, reviewID, ulid string) error {
	_, err := c.do(ctx, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/reviews/%s/reviewers", ns, repo, reviewID),
		map[string]string{"reviewer_ulid": ulid})
	return err
}
