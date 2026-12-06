package checkagent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// Agent serves the webhook builder's deliveries. It answers each one at
// once and does the work in the background: GitStack gives a delivery 10
// seconds and retries anything but a 2xx, with the same delivery id.
type Agent struct {
	cfg      Config
	reviewer Reviewer
	client   *http.Client
	log      *slog.Logger
	now      func() time.Time
	slots    chan struct{}

	mu   sync.Mutex
	jobs map[string]*job
	wg   sync.WaitGroup
}

// job is one request's work, by request id.
type job struct {
	cancel context.CancelFunc
	// cancelled: a cancel came for it, perhaps before the request.
	cancelled bool
	done      bool
	at        time.Time
}

// jobMemory is how long a request id is remembered, so a retried or late
// delivery for it starts nothing.
const jobMemory = 48 * time.Hour

// maxDeliveryBytes caps a delivery's body.
const maxDeliveryBytes = 1 << 20

// New is an agent with cfg. A nil reviewer is Claude, with cfg's key and
// model.
func New(cfg Config, reviewer Reviewer, logger *slog.Logger) (*Agent, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if reviewer == nil {
		reviewer = NewClaude(cfg.APIKey, cfg.ModelBaseURL, cfg.Model, cfg.Effort, cfg.ModelRetries)
	}
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.MaxJobs < 1 {
		cfg.MaxJobs = DefaultMaxJobs
	}
	if cfg.MaxFindings < 1 || cfg.MaxFindings > MaxFindings {
		cfg.MaxFindings = MaxFindings
	}
	if cfg.MaxDiffBytes < 1 {
		cfg.MaxDiffBytes = DefaultMaxDiffBytes
	}
	if cfg.MaxFiles < 1 {
		cfg.MaxFiles = DefaultMaxFiles
	}
	if cfg.MaxPromptBytes < 1 {
		cfg.MaxPromptBytes = DefaultMaxPromptBytes
	}
	return &Agent{
		cfg: cfg, reviewer: reviewer, log: logger, now: time.Now,
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		slots: make(chan struct{}, cfg.MaxJobs),
		jobs:  map[string]*job{},
	}, nil
}

// Wait waits for the requests in progress to finish.
func (a *Agent) Wait() { a.wg.Wait() }

var (
	repoRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	requestRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
)

// ServeHTTP takes one delivery.
func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST a delivery", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDeliveryBytes))
	if err != nil {
		http.Error(w, "the body is too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !Verify(r.Header.Get(SignatureHeader), body, a.cfg.SigningSecret, a.now()) {
		a.log.Warn("check-agent: refused a delivery with a bad or stale signature")
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var d Delivery
	if err := json.Unmarshal(body, &d); err != nil {
		http.Error(w, "the body is not a delivery", http.StatusBadRequest)
		return
	}
	switch d.Event {
	case EventTest:
		w.WriteHeader(http.StatusOK)
	case EventChecks:
		if !requestRe.MatchString(d.Request) || !repoRe.MatchString(d.Repo) || !validSHA(d.Target.SHA) || len(d.Checks) == 0 {
			http.Error(w, "the delivery is missing its request, repo, target or checks", http.StatusBadRequest)
			return
		}
		a.start(d)
		w.WriteHeader(http.StatusAccepted)
	case EventCancel:
		if !requestRe.MatchString(d.Request) {
			http.Error(w, "the cancel names no request", http.StatusBadRequest)
			return
		}
		a.stop(d.Request)
		w.WriteHeader(http.StatusAccepted)
	default:
		// An event this agent does not know asks it for nothing.
		w.WriteHeader(http.StatusAccepted)
	}
}

// start runs d's request in the background, unless it ran, runs, or was
// cancelled already.
func (a *Agent) start(d Delivery) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forget()
	if _, ok := a.jobs[d.Request]; ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{cancel: cancel, at: a.now()}
	a.jobs[d.Request] = j
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer cancel()
		a.run(ctx, d, j)
		a.mu.Lock()
		j.done = true
		a.mu.Unlock()
	}()
}

// stop cancels request's work, or keeps it from starting.
func (a *Agent) stop(request string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forget()
	j, ok := a.jobs[request]
	if !ok {
		a.jobs[request] = &job{cancelled: true, done: true, at: a.now()}
		return
	}
	if !j.done {
		j.cancelled = true
		j.cancel()
	}
}

// isCancelled reports whether j had a cancel.
func (a *Agent) isCancelled(j *job) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return j.cancelled
}

// forget drops finished requests older than jobMemory. a.mu is held.
func (a *Agent) forget() {
	for id, j := range a.jobs {
		if j.done && a.now().Sub(j.at) > jobMemory {
			delete(a.jobs, id)
		}
	}
}
