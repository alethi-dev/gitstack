package checkagent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The unit tests run the agent between two fakes: a GitStack that serves
// one repo over git's smart HTTP (git http-backend) and records what the
// checks API is sent, and a Messages API that answers what each test
// says.

const (
	testSecret = "test-signing-secret"
	testToken  = "gsi_test-builder-token"
	testAPIKey = "sk-ant-test-key"
)

// fakeGitStack is a GitStack with one repo, acme/api.
type fakeGitStack struct {
	t      *testing.T
	srv    *httptest.Server
	work   string // the repo's working copy
	mu     sync.Mutex
	posts  []Result
	shas   []string // the commit each post was on
	fetchs int
}

func newFakeGitStack(t *testing.T) *fakeGitStack {
	t.Helper()
	root := t.TempDir()
	f := &fakeGitStack{t: t, work: filepath.Join(root, "acme", "api")}
	gitIn(t, "", "init", "-q", "-b", "main", f.work)
	gitIn(t, f.work, "config", "uploadpack.allowAnySHA1InWant", "true")
	gitIn(t, f.work, "config", "uploadpack.allowFilter", "true")
	gitIn(t, f.work, "config", "http.uploadpack", "true")
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(gitIn(t, "", "--exec-path")), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/repos/{ns}/{name}/commits/{sha}/checks", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			http.Error(w, `{"error":{"code":"unauthorized","message":"bad token"}}`, http.StatusUnauthorized)
			return
		}
		var res Result
		if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		f.mu.Lock()
		f.posts = append(f.posts, res)
		f.shas = append(f.shas, r.PathValue("sha"))
		f.mu.Unlock()
		w.WriteHeader(201)
	})
	mux.HandleFunc("/acme/api/.git/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="gitstack"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		if strings.HasSuffix(r.URL.Path, "git-upload-pack") {
			f.fetchs++
		}
		f.mu.Unlock()
		backend.ServeHTTP(w, r)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// cloneURL is the repo's clone URL. git http-backend serves the working
// copy's .git directory.
func (f *fakeGitStack) cloneURL() string { return f.srv.URL + "/acme/api/.git" }

// commit writes files (path to body; "" deletes) and commits them,
// answering the commit's id.
func (f *fakeGitStack) commit(files map[string]string, msg string) string {
	f.t.Helper()
	for path, body := range files {
		full := filepath.Join(f.work, path)
		if body == "" {
			gitIn(f.t, f.work, "rm", "-q", path)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
		gitIn(f.t, f.work, "add", path)
	}
	gitIn(f.t, f.work, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", msg)
	return strings.TrimSpace(gitIn(f.t, f.work, "rev-parse", "HEAD"))
}

// results are the posts so far.
func (f *fakeGitStack) results() []Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Result(nil), f.posts...)
}

// final is check name's last post, waiting until one that is not running
// comes.
func (f *fakeGitStack) final(name string) Result {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		posts := f.results()
		for i := len(posts) - 1; i >= 0; i-- {
			if posts[i].Name == name && posts[i].Outcome != OutcomeRunning {
				return posts[i]
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("no final result for %s; posts = %+v", name, f.results())
	return Result{}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// fakeModel is the Messages API.
type fakeModel struct {
	srv *httptest.Server
	mu  sync.Mutex
	// bodies are the requests' JSON bodies; keys the API keys they carried.
	bodies []map[string]any
	keys   []string
	// answer is what a call answers: an HTTP status and a body. nil
	// answers review.
	answer func(r *http.Request, body map[string]any) (int, string)
	review Review
}

func newFakeModel(t *testing.T) *fakeModel {
	t.Helper()
	m := &fakeModel{review: Review{Outcome: OutcomePass, Summary: "Looks fine.", Labels: []string{}, Findings: []ModelFinding{}}}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		m.mu.Lock()
		m.bodies = append(m.bodies, body)
		key := r.Header.Get("X-Api-Key")
		if key == "" {
			key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		m.keys = append(m.keys, key)
		answer, review := m.answer, m.review
		m.mu.Unlock()
		status, out := 200, messageJSON(review, "end_turn")
		if answer != nil {
			status, out = answer(r, body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, out)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *fakeModel) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// lastUserText is the last request's user message.
func (m *fakeModel) lastUserText(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.bodies) == 0 {
		t.Fatal("the model was never called")
	}
	b, _ := json.Marshal(m.bodies[len(m.bodies)-1]["messages"])
	var msgs []struct {
		Content []struct{ Text string } `json:"content"`
	}
	_ = json.Unmarshal(b, &msgs)
	if len(msgs) == 0 || len(msgs[0].Content) == 0 {
		t.Fatalf("no user message in %s", b)
	}
	return msgs[0].Content[0].Text
}

// messageJSON is a Messages API answer whose text is rev as JSON.
func messageJSON(rev Review, stop string) string {
	text, _ := json.Marshal(rev)
	msg := map[string]any{
		"id": "msg_test", "type": "message", "role": "assistant", "model": DefaultModel,
		"content":     []map[string]any{{"type": "text", "text": string(text)}},
		"stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 10},
	}
	b, _ := json.Marshal(msg)
	return string(b)
}

// rig is an agent between the fakes.
type rig struct {
	t     *testing.T
	gs    *fakeGitStack
	model *fakeModel
	agent *Agent
	srv   *httptest.Server
	logs  *lockedWriter
}

func newRig(t *testing.T, tweak func(*Config)) *rig {
	t.Helper()
	gs, model := newFakeGitStack(t), newFakeModel(t)
	cfg := Config{
		GitStackURL: gs.srv.URL, SigningSecret: testSecret, BuilderToken: testToken,
		APIKey: testAPIKey, ModelBaseURL: model.srv.URL, Model: DefaultModel, Effort: DefaultEffort,
		MaxDiffBytes: DefaultMaxDiffBytes, MaxFiles: DefaultMaxFiles, MaxPromptBytes: DefaultMaxPromptBytes,
		MaxFindings: MaxFindings, MaxJobs: 2, WorkDir: t.TempDir(), DeadlineMargin: time.Second,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	logs := &lockedWriter{w: &bytes.Buffer{}}
	agent, err := New(cfg, nil, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(agent)
	t.Cleanup(func() {
		srv.Close()
		agent.Wait()
	})
	return &rig{t: t, gs: gs, model: model, agent: agent, srv: srv, logs: logs}
}

// deliver posts d, signed with secret at ts, and answers the status.
func (r *rig) deliverSigned(d Delivery, secret string, ts time.Time) int {
	r.t.Helper()
	body, _ := json.Marshal(d)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, r.srv.URL, bytes.NewReader(body))
	req.Header.Set(SignatureHeader, Sign(body, secret, ts))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func (r *rig) deliver(d Delivery) {
	r.t.Helper()
	if status := r.deliverSigned(d, testSecret, time.Now()); status != http.StatusAccepted {
		r.t.Fatalf("delivery answered %d, want 202", status)
	}
}

// reviewDelivery asks for checks on base..sha.
func (r *rig) reviewDelivery(request, base, sha string, checks ...CheckSpec) Delivery {
	return Delivery{
		Delivery: request + "-d", Request: request, Event: EventChecks, Repo: "acme/api",
		Target: Target{Kind: TargetReview, Review: "R1", Base: base, SHA: sha, Stack: "dana/feat"},
		Checks: checks, CloneURL: r.gs.cloneURL(),
		Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.(*bytes.Buffer).String()
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
