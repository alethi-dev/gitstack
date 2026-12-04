// Package fakebuildkite is a stand-in for Buildkite: the slice of its REST
// API the connector calls (the access token, listing, creating and reading
// a pipeline's builds) and its signed webhook deliveries. Tests drive it
// from Go; the dev sandbox (GITSTACK_BUILDKITE_MODE=local) serves it with
// a small page under Path where a person sets the webhook, as they would
// in Buildkite's notification settings, and moves builds on.
//
// It runs nothing: a build stays scheduled until SetState (or the page)
// moves it.
package fakebuildkite

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
)

// Path is where the sandbox serves the stand-in: its page at Path, its API
// at Path+"/api" (the connector's BaseURL).
const Path = "/_dev/buildkite"

// Options configure a Fake.
type Options struct {
	// Token is the API token it accepts; Scopes the scopes it reports.
	Token  string
	Scopes []string
	// Pipelines are the "<org>/<pipeline>" slugs that exist.
	Pipelines []string
	// Steps are the step keys every build runs, one command job each;
	// none runs one job with no key.
	Steps []string
	// Client delivers webhooks; nil is http.DefaultClient.
	Client *http.Client
	// Now is its clock; nil is time.Now.
	Now func() time.Time
}

// Build is one build.
type Build struct {
	ID         string            `json:"id"`
	Number     int64             `json:"number"`
	State      string            `json:"state"`
	Blocked    bool              `json:"blocked"`
	Commit     string            `json:"commit"`
	Branch     string            `json:"branch"`
	Message    string            `json:"message"`
	WebURL     string            `json:"web_url"`
	Env        map[string]string `json:"env"`
	MetaData   map[string]string `json:"meta_data"`
	Author     map[string]string `json:"author,omitempty"`
	CreatedAt  string            `json:"created_at"`
	StartedAt  string            `json:"started_at,omitempty"`
	FinishedAt string            `json:"finished_at,omitempty"`
	Pipeline   struct {
		Slug string `json:"slug"`
	} `json:"pipeline"`
	Jobs []Job `json:"jobs"`
	// IgnoreBranchFilters is the create request's
	// ignore_pipeline_branch_filters.
	IgnoreBranchFilters bool   `json:"-"`
	Org                 string `json:"-"`
}

// Job is one command job of a build.
type Job struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	StepKey string `json:"step_key,omitempty"`
	State   string `json:"state"`
	WebURL  string `json:"web_url"`
	Retried bool   `json:"retried"`
	// ExitStatus is the command's exit status once it finished, nil
	// before (and for a job that never ran).
	ExitStatus *int   `json:"exit_status"`
	CreatedAt  string `json:"created_at,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// Fake is the stand-in.
type Fake struct {
	opts Options

	mu       sync.Mutex
	builds   []*Build
	next     map[string]int64
	hookURL  string
	secret   string
	drop     bool
	calls    []string
	lastHook error
}

// New makes a Fake.
func New(opts Options) *Fake {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Client == nil {
		opts.Client = http.DefaultClient
	}
	return &Fake{opts: opts, next: map[string]int64{}}
}

// SetWebhook sets where it delivers build events and the secret it signs
// them with.
func (f *Fake) SetWebhook(u, secret string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hookURL, f.secret = u, secret
}

// DropWebhooks makes it stop (or resume) delivering, as if deliveries were
// lost.
func (f *Fake) DropWebhooks(drop bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drop = drop
}

// Builds is a copy of every build, oldest first.
func (f *Fake) Builds() []Build {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Build, 0, len(f.builds))
	for _, b := range f.builds {
		out = append(out, *b)
	}
	return out
}

// Calls is every API call as "METHOD path?query", in order.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// LastDeliveryErr is the outcome of the last webhook delivery.
func (f *Fake) LastDeliveryErr() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastHook
}

func (f *Fake) stamp() string { return f.opts.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// SetState moves build number of org/pipeline to state (running, passed,
// failed, ...) and delivers its event: build.running for running,
// build.finished for a finished state. It returns the delivery's error.
func (f *Fake) SetState(ctx context.Context, org, pipeline string, number int64, state string) error {
	return f.setState(ctx, org, pipeline, number, state, true)
}

// setState is SetState; jobs false leaves the jobs as they are (the build
// finishing because its jobs did).
func (f *Fake) setState(ctx context.Context, org, pipeline string, number int64, state string, jobs bool) error {
	f.mu.Lock()
	var b *Build
	for _, x := range f.builds {
		if x.Org == org && x.Pipeline.Slug == pipeline && x.Number == number {
			b = x
		}
	}
	if b == nil {
		f.mu.Unlock()
		return fmt.Errorf("fakebuildkite: no build %s/%s#%d", org, pipeline, number)
	}
	b.State = state
	for i := range b.Jobs {
		if jobs && !b.Jobs[i].Retried {
			j := &b.Jobs[i]
			j.State = jobState(state)
			if j.State != "scheduled" && j.StartedAt == "" {
				j.StartedAt = f.stamp()
			}
			if j.State != "scheduled" && j.State != "running" {
				j.FinishedAt = f.stamp()
				j.ExitStatus = exitOf(j.State)
			}
		}
	}
	event := "build.running"
	switch state {
	case "running":
		if b.StartedAt == "" {
			b.StartedAt = f.stamp()
		}
	case "scheduled":
		event = "build.scheduled"
	default:
		if b.StartedAt == "" {
			b.StartedAt = f.stamp()
		}
		b.FinishedAt = f.stamp()
		event = "build.finished"
	}
	snapshot := *b
	f.mu.Unlock()
	return f.deliver(ctx, event, snapshot)
}

// deliver sends one signed build event to the webhook, unless none is set
// or deliveries are dropped.
func (f *Fake) deliver(ctx context.Context, event string, b Build) error {
	f.mu.Lock()
	hook, secret, drop := f.hookURL, f.secret, f.drop
	f.mu.Unlock()
	if hook == "" || drop {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"event": event, "build": b, "pipeline": map[string]string{"slug": b.Pipeline.Slug},
		"sender": map[string]string{"id": "fake", "name": "Fake Buildkite"},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Buildkite-Event", event)
	req.Header.Set("X-Buildkite-Signature", buildkite.Sign(body, secret, f.opts.Now()))
	res, err := f.opts.Client.Do(req)
	if err == nil {
		res.Body.Close()
		if res.StatusCode/100 != 2 {
			err = fmt.Errorf("fakebuildkite: webhook answered %d", res.StatusCode)
		}
	}
	f.mu.Lock()
	f.lastHook = err
	f.mu.Unlock()
	return err
}

// API is the REST API, rooted at /v2.
func (f *Fake) API() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/access-token", f.auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"uuid": "fake-token", "scopes": f.opts.Scopes})
	}))
	mux.HandleFunc("GET /v2/organizations/{org}/pipelines/{pipeline}/builds", f.auth(f.listBuilds))
	mux.HandleFunc("POST /v2/organizations/{org}/pipelines/{pipeline}/builds", f.auth(f.createBuild))
	mux.HandleFunc("GET /v2/organizations/{org}/pipelines/{pipeline}/builds/{number}", f.auth(f.getBuild))
	mux.HandleFunc("PUT /v2/organizations/{org}/pipelines/{pipeline}/builds/{number}/rebuild", f.auth(f.rebuild))
	mux.HandleFunc("PUT /v2/organizations/{org}/pipelines/{pipeline}/builds/{number}/jobs/{job}/retry", f.auth(f.retryJob))
	mux.HandleFunc("PUT /v2/organizations/{org}/pipelines/{pipeline}/builds/{number}/cancel", f.auth(f.cancelBuild))
	return mux
}

func (f *Fake) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+f.opts.Token || f.opts.Token == "" {
			writeJSON(w, 401, map[string]string{"message": "Authentication required"})
			return
		}
		next(w, r)
	}
}

func (f *Fake) pipelineOK(w http.ResponseWriter, r *http.Request) (org, pipeline string, ok bool) {
	org, pipeline = r.PathValue("org"), r.PathValue("pipeline")
	if !slices.Contains(f.opts.Pipelines, org+"/"+pipeline) {
		writeJSON(w, 404, map[string]string{"message": "No pipeline found"})
		return "", "", false
	}
	return org, pipeline, true
}

func (f *Fake) listBuilds(w http.ResponseWriter, r *http.Request) {
	org, pipeline, ok := f.pipelineOK(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	meta := map[string]string{}
	for k, v := range q {
		if strings.HasPrefix(k, "meta_data[") && strings.HasSuffix(k, "]") && len(v) > 0 {
			meta[strings.TrimSuffix(strings.TrimPrefix(k, "meta_data["), "]")] = v[0]
		}
	}
	f.mu.Lock()
	out := []Build{}
	for i := len(f.builds) - 1; i >= 0; i-- { // newest first, as Buildkite lists
		b := f.builds[i]
		if b.Org != org || b.Pipeline.Slug != pipeline {
			continue
		}
		if c := q.Get("commit"); c != "" && b.Commit != c {
			continue
		}
		match := true
		for k, v := range meta {
			if b.MetaData[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, *b)
		}
	}
	f.mu.Unlock()
	if n, err := strconv.Atoi(q.Get("per_page")); err == nil && n > 0 && len(out) > n {
		out = out[:n]
	}
	writeJSON(w, 200, out)
}

func (f *Fake) createBuild(w http.ResponseWriter, r *http.Request) {
	org, pipeline, ok := f.pipelineOK(w, r)
	if !ok {
		return
	}
	var in struct {
		Commit                      string            `json:"commit"`
		Branch                      string            `json:"branch"`
		Message                     string            `json:"message"`
		Env                         map[string]string `json:"env"`
		MetaData                    map[string]string `json:"meta_data"`
		Author                      map[string]string `json:"author"`
		IgnorePipelineBranchFilters bool              `json:"ignore_pipeline_branch_filters"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Commit == "" || in.Branch == "" {
		writeJSON(w, 422, map[string]string{"message": "Validation failed: commit and branch are required"})
		return
	}
	f.mu.Lock()
	key := org + "/" + pipeline
	f.next[key]++
	b := &Build{
		ID: fmt.Sprintf("fake-%s-%d", key, f.next[key]), Number: f.next[key], State: "scheduled",
		Commit: in.Commit, Branch: in.Branch, Message: in.Message, Env: in.Env, MetaData: in.MetaData, Author: in.Author,
		CreatedAt: f.stamp(), IgnoreBranchFilters: in.IgnorePipelineBranchFilters, Org: org,
		WebURL: fmt.Sprintf("https://buildkite.com/%s/%s/builds/%d", org, pipeline, f.next[key]),
	}
	b.Pipeline.Slug = pipeline
	b.Jobs = f.newJobs(b)
	f.builds = append(f.builds, b)
	snapshot := *b
	f.mu.Unlock()
	writeJSON(w, 201, snapshot)
	go func() { _ = f.deliver(context.Background(), "build.scheduled", snapshot) }()
}

func (f *Fake) getBuild(w http.ResponseWriter, r *http.Request) {
	org, pipeline, ok := f.pipelineOK(w, r)
	if !ok {
		return
	}
	n, _ := strconv.ParseInt(r.PathValue("number"), 10, 64)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.builds {
		if b.Org == org && b.Pipeline.Slug == pipeline && b.Number == n {
			writeJSON(w, 200, *b)
			return
		}
	}
	writeJSON(w, 404, map[string]string{"message": "No build found"})
}

// jobState is the state a job takes when its build moves to state.
func jobState(state string) string {
	switch state {
	case "scheduled", "running", "passed", "failed", "canceled":
		return state
	}
	return "failed"
}

// newJobs is b's jobs: one per configured step. The caller holds f.mu.
func (f *Fake) newJobs(b *Build) []Job {
	steps := f.opts.Steps
	if len(steps) == 0 {
		steps = []string{""}
	}
	out := make([]Job, 0, len(steps))
	for _, k := range steps {
		id := fmt.Sprintf("job-%s-%d-%s-%d", b.Pipeline.Slug, b.Number, k, len(out))
		name := k
		if name == "" {
			name = "build"
		}
		out = append(out, Job{ID: id, Type: "script", Name: name, StepKey: k, State: "scheduled", WebURL: b.WebURL + "#" + id, CreatedAt: f.stamp()})
	}
	return out
}

// findBuild is org/pipeline's build number. The caller holds f.mu.
func (f *Fake) findBuild(org, pipeline string, number int64) *Build {
	for _, b := range f.builds {
		if b.Org == org && b.Pipeline.Slug == pipeline && b.Number == number {
			return b
		}
	}
	return nil
}

// exitOf is the exit status a job that ended in state reports: 0 passed,
// 1 failed, none for a job stopped before it ran to its end.
func exitOf(state string) *int {
	var code int
	switch state {
	case "passed":
	case "failed":
		code = 1
	default:
		return nil
	}
	return &code
}

// SetJobState moves the job of step key in build number to state and
// delivers job.finished (or job.started) for it. Once every current job
// has finished, the build finishes too (failed when one failed), and its
// build.finished is delivered after.
func (f *Fake) SetJobState(ctx context.Context, org, pipeline string, number int64, key, state string) error {
	return f.SetJobExit(ctx, org, pipeline, number, key, state, nil)
}

// SetJobExit is SetJobState with the exit status the job reports; nil is
// the state's own (0 passed, 1 failed).
func (f *Fake) SetJobExit(ctx context.Context, org, pipeline string, number int64, key, state string, exit *int) error {
	f.mu.Lock()
	b := f.findBuild(org, pipeline, number)
	var j *Job
	if b != nil {
		for i := range b.Jobs {
			if b.Jobs[i].StepKey == key && !b.Jobs[i].Retried {
				j = &b.Jobs[i]
			}
		}
	}
	if j == nil {
		f.mu.Unlock()
		return fmt.Errorf("fakebuildkite: no job %s in %s/%s#%d", key, org, pipeline, number)
	}
	j.State = state
	event := "job.finished"
	if state == "running" {
		j.StartedAt, event = f.stamp(), "job.started"
	} else {
		if j.StartedAt == "" {
			j.StartedAt = f.stamp()
		}
		j.FinishedAt = f.stamp()
		j.ExitStatus = exitOf(state)
		if exit != nil {
			j.ExitStatus = exit
		}
	}
	jobCopy := *j
	buildState := "passed"
	for _, x := range b.Jobs {
		switch {
		case x.Retried:
		case x.State == "scheduled" || x.State == "running":
			buildState = "running"
		case x.State != "passed" && buildState != "running":
			buildState = "failed"
		}
	}
	buildCopy := *b
	f.mu.Unlock()
	if err := f.deliverJob(ctx, event, jobCopy, buildCopy); err != nil {
		return err
	}
	if buildState != "running" && buildState != buildCopy.State {
		return f.setState(ctx, org, pipeline, number, buildState, false)
	}
	return nil
}

// deliverJob sends one signed job event.
func (f *Fake) deliverJob(ctx context.Context, event string, j Job, b Build) error {
	f.mu.Lock()
	hook, secret, drop := f.hookURL, f.secret, f.drop
	f.mu.Unlock()
	if hook == "" || drop {
		return nil
	}
	body, err := json.Marshal(map[string]any{"event": event, "job": j, "build": b, "pipeline": map[string]string{"slug": b.Pipeline.Slug}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Buildkite-Event", event)
	req.Header.Set("X-Buildkite-Signature", buildkite.Sign(body, secret, f.opts.Now()))
	res, err := f.opts.Client.Do(req)
	if err == nil {
		res.Body.Close()
		if res.StatusCode/100 != 2 {
			err = fmt.Errorf("fakebuildkite: webhook answered %d", res.StatusCode)
		}
	}
	return err
}

func (f *Fake) rebuild(w http.ResponseWriter, r *http.Request) {
	org, pipeline, ok := f.pipelineOK(w, r)
	if !ok {
		return
	}
	n, _ := strconv.ParseInt(r.PathValue("number"), 10, 64)
	f.mu.Lock()
	old := f.findBuild(org, pipeline, n)
	if old == nil {
		f.mu.Unlock()
		writeJSON(w, 404, map[string]string{"message": "No build found"})
		return
	}
	key := org + "/" + pipeline
	f.next[key]++
	nb := &Build{ID: fmt.Sprintf("fake-%s-%d", key, f.next[key]), Number: f.next[key], State: "scheduled", Commit: old.Commit,
		Branch: old.Branch, Message: old.Message, Env: old.Env, MetaData: old.MetaData, Author: old.Author, CreatedAt: f.stamp(),
		IgnoreBranchFilters: old.IgnoreBranchFilters, Org: org, WebURL: fmt.Sprintf("https://buildkite.com/%s/%s/builds/%d", org, pipeline, f.next[key])}
	nb.Pipeline.Slug = pipeline
	nb.Jobs = f.newJobs(nb)
	f.builds = append(f.builds, nb)
	snapshot := *nb
	f.mu.Unlock()
	writeJSON(w, 200, snapshot)
}

func (f *Fake) retryJob(w http.ResponseWriter, r *http.Request) {
	org, pipeline, ok := f.pipelineOK(w, r)
	if !ok {
		return
	}
	n, _ := strconv.ParseInt(r.PathValue("number"), 10, 64)
	f.mu.Lock()
	b := f.findBuild(org, pipeline, n)
	var old *Job
	if b != nil {
		for i := range b.Jobs {
			if b.Jobs[i].ID == r.PathValue("job") {
				old = &b.Jobs[i]
			}
		}
	}
	if old == nil || old.Retried || (old.State != "failed" && old.State != "timed_out" && old.State != "canceled") {
		f.mu.Unlock()
		writeJSON(w, 422, map[string]string{"message": "Only failed, timed out or canceled jobs can be retried"})
		return
	}
	old.Retried = true
	nj := Job{ID: old.ID + "-retry", Type: "script", Name: old.Name, StepKey: old.StepKey, State: "scheduled", WebURL: b.WebURL + "#" + old.ID + "-retry", CreatedAt: f.stamp()}
	b.Jobs = append(b.Jobs, nj)
	b.State, b.FinishedAt = "running", ""
	f.mu.Unlock()
	writeJSON(w, 200, nj)
}

// cancelBuild cancels a build still going, as Buildkite does: the build
// and its unfinished jobs end canceled, and build.finished is delivered.
// A finished build is Buildkite's 422.
func (f *Fake) cancelBuild(w http.ResponseWriter, r *http.Request) {
	org, pipeline, ok := f.pipelineOK(w, r)
	if !ok {
		return
	}
	n, _ := strconv.ParseInt(r.PathValue("number"), 10, 64)
	f.mu.Lock()
	b := f.findBuild(org, pipeline, n)
	if b == nil {
		f.mu.Unlock()
		writeJSON(w, 404, map[string]string{"message": "No build found"})
		return
	}
	switch b.State {
	case "scheduled", "running", "blocked", "creating", "waiting", "failing":
	default:
		f.mu.Unlock()
		writeJSON(w, 422, map[string]string{"message": "Build can't be canceled because it's already finished"})
		return
	}
	b.State, b.FinishedAt = "canceled", f.stamp()
	for i := range b.Jobs {
		if j := &b.Jobs[i]; j.State == "scheduled" || j.State == "running" {
			j.State, j.FinishedAt = "canceled", f.stamp()
		}
	}
	snapshot := *b
	snapshot.Jobs = slices.Clone(b.Jobs)
	f.mu.Unlock()
	writeJSON(w, 200, snapshot)
	go func() { _ = f.deliver(context.Background(), "build.finished", snapshot) }()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Handler serves the stand-in under Path: its page at Path, the API under
// Path+"/api", for the sandbox.
func (f *Fake) Handler() http.Handler {
	api := http.StripPrefix(Path+"/api", f.API())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasPrefix(p, Path+"/api/"):
			api.ServeHTTP(w, r)
		case p == Path || p == Path+"/":
			f.page(w, r)
		case p == Path+"/webhook" && r.Method == http.MethodPost:
			f.SetWebhook(strings.TrimSpace(r.FormValue("url")), strings.TrimSpace(r.FormValue("secret")))
			http.Redirect(w, r, Path+"/", http.StatusSeeOther)
		case p == Path+"/job" && r.Method == http.MethodPost:
			n, _ := strconv.ParseInt(r.FormValue("number"), 10, 64)
			var exit *int
			if v, err := strconv.Atoi(r.FormValue("exit_status")); err == nil {
				exit = &v
			}
			err := f.SetJobExit(r.Context(), r.FormValue("org"), r.FormValue("pipeline"), n, r.FormValue("key"), r.FormValue("state"), exit)
			target := Path + "/"
			if err != nil {
				target += "?err=" + url.QueryEscape(err.Error())
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
		case p == Path+"/state" && r.Method == http.MethodPost:
			n, _ := strconv.ParseInt(r.FormValue("number"), 10, 64)
			err := f.SetState(r.Context(), r.FormValue("org"), r.FormValue("pipeline"), n, r.FormValue("state"))
			target := Path + "/"
			if err != nil {
				target += "?err=" + url.QueryEscape(err.Error())
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
		default:
			http.NotFound(w, r)
		}
	})
}

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Fake Buildkite</title>
<style>body{font:14px system-ui,sans-serif;margin:24px;max-width:960px}table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid #ddd;padding:6px;text-align:left}code{font-size:12px}form{display:inline}input[type=text]{width:420px}</style>
</head><body>
<h1>Fake Buildkite</h1>
<p>The dev sandbox's stand-in for Buildkite. Pipelines: {{range .Pipelines}}<code>{{.}}</code> {{end}}. API token: <code>{{.Token}}</code></p>
{{if .Err}}<p role="alert">{{.Err}}</p>{{end}}
<h2>Webhook</h2>
<form method="post" action="{{.Path}}/webhook">
<p><label>URL <input type="text" name="url" value="{{.HookURL}}"></label></p>
<p><label>Token (signature mode) <input type="text" name="secret" value="{{.Secret}}"></label></p>
<button type="submit">Save</button></form>
{{if .LastErr}}<p>Last delivery: {{.LastErr}}</p>{{end}}
<h2>Builds</h2>
<table><tr><th>Build</th><th>Commit</th><th>Branch</th><th>Message</th><th>State</th><th></th></tr>
{{range .Builds}}<tr><td>{{.Org}}/{{.Pipeline.Slug}} #{{.Number}}</td><td><code>{{printf "%.12s" .Commit}}</code></td><td>{{.Branch}}</td><td>{{.Message}}</td><td>{{.State}}</td>
<td>{{$b := .}}{{range $.States}}<form method="post" action="{{$.Path}}/state"><input type="hidden" name="org" value="{{$b.Org}}"><input type="hidden" name="pipeline" value="{{$b.Pipeline.Slug}}"><input type="hidden" name="number" value="{{$b.Number}}"><input type="hidden" name="state" value="{{.}}"><button type="submit">{{.}}</button></form> {{end}}</td></tr>
{{range .Jobs}}{{if and .StepKey (not .Retried)}}<tr><td></td><td colspan="3">step <code>{{.StepKey}}</code></td><td>{{.State}}</td><td>{{$j := .}}{{range $.States}}<form method="post" action="{{$.Path}}/job"><input type="hidden" name="org" value="{{$b.Org}}"><input type="hidden" name="pipeline" value="{{$b.Pipeline.Slug}}"><input type="hidden" name="number" value="{{$b.Number}}"><input type="hidden" name="key" value="{{$j.StepKey}}"><input type="hidden" name="state" value="{{.}}"><button type="submit">{{.}}</button></form> {{end}}</td></tr>{{end}}{{end}}
{{else}}<tr><td colspan="6">No builds yet. Land a review that requires this pipeline's check.</td></tr>{{end}}
</table></body></html>`))

func (f *Fake) page(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	data := map[string]any{"Path": Path, "Pipelines": f.opts.Pipelines, "Token": f.opts.Token, "HookURL": f.hookURL,
		"Secret": f.secret, "Err": r.URL.Query().Get("err"), "States": []string{"running", "passed", "failed", "canceled"}}
	if f.lastHook != nil {
		data["LastErr"] = f.lastHook.Error()
	}
	f.mu.Unlock()
	builds := f.Builds()
	slices.Reverse(builds)
	data["Builds"] = builds
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = pageTmpl.Execute(w, data)
}

// The sandbox's stand-in: the API token it accepts and the pipelines it
// has.
const SandboxToken = "bkua_sandbox_local"

// SandboxPipelines are the pipelines the sandbox's stand-in has.
var SandboxPipelines = []string{"sandbox/ci", "sandbox/deploy"}

// SandboxSteps are the keyed steps each of the sandbox stand-in's builds
// runs, one check each (ci/lint, ci/test).
var SandboxSteps = []string{"lint", "test"}

// InProcess is a client whose requests h serves in-process, whatever host
// they name: the sandbox's server reaches its stand-in, and the stand-in
// the server's webhook, with no network or TLS between them.
func InProcess(h func() http.Handler) *http.Client {
	return &http.Client{Transport: inProcess{h}, Timeout: 30 * time.Second}
}

type inProcess struct{ h func() http.Handler }

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := &recorder{header: http.Header{}, code: http.StatusOK}
	t.h().ServeHTTP(rec, req)
	return &http.Response{
		StatusCode: rec.code, Status: http.StatusText(rec.code), Header: rec.header,
		Body: io.NopCloser(bytes.NewReader(rec.body.Bytes())), ContentLength: int64(rec.body.Len()),
		Request: req, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
	}, nil
}

type recorder struct {
	header http.Header
	body   bytes.Buffer
	code   int
	wrote  bool
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.code, r.wrote = code, true
	}
}
func (r *recorder) Write(p []byte) (int, error) {
	r.wrote = true
	return r.body.Write(p)
}
