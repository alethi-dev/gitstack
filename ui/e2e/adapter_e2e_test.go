//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker/fakeadapter"
)

// e2eAdapter is the fake tracker adapter issue-trackers.spec.ts connects:
// two open issues, "101" and "102". The spec gives it the signing secret
// the connect made (POST /_e2e/adapter/secret) and makes it fail
// (POST /_e2e/adapter/fail, a status; 0 answers again).
type e2eAdapter struct{ fake *fakeadapter.Fake }

func newE2EAdapter() *e2eAdapter {
	a := &e2eAdapter{fake: fakeadapter.New("")}
	a.fake.Add("Refunds round the wrong way on JPY", "open", "bug")
	a.fake.Add("Webhook retries ignore Retry-After", "open")
	return a
}

func (a *e2eAdapter) register(mux *http.ServeMux) {
	mux.Handle("POST /_e2e/adapter", a.fake)
	mux.HandleFunc("POST /_e2e/adapter/secret", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		a.fake.SetSecret(strings.TrimSpace(string(b)))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /_e2e/adapter/fail", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		status, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		a.fake.Fail(status)
		w.WriteHeader(http.StatusNoContent)
	})
}
