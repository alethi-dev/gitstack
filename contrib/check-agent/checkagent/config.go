package checkagent

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the agent's settings. LoadConfig reads them from the
// environment.
type Config struct {
	// Listen is the address the agent serves deliveries on.
	Listen string
	// GitStackURL is the server's base URL (https://gitstack.example.com).
	// Results go to its checks API, and a delivery's clone_url must be on
	// it: the builder token is sent nowhere else.
	GitStackURL string
	// SigningSecret checks each delivery's signature; BuilderToken fetches
	// the repo and posts results. Both are shown once when the builder is
	// added.
	SigningSecret string
	BuilderToken  string
	// APIKey is the Anthropic API key; ModelBaseURL, when set, replaces
	// the API's URL (a proxy, or a test's fake).
	APIKey       string
	ModelBaseURL string
	// Model and Effort are the model asked and its effort ("" is the
	// model's default).
	Model  string
	Effort string
	// ModelRetries is how many times a failed model call is tried again.
	ModelRetries int
	// MaxDiffBytes and MaxFiles cap the diff sent to the model; past them
	// the summary says what was left out.
	MaxDiffBytes int
	MaxFiles     int
	// MaxPromptBytes caps a check's prompt file.
	MaxPromptBytes int
	// MaxFindings caps the findings a result carries (at most 100).
	MaxFindings int
	// MaxJobs is how many requests run at once; the rest wait.
	MaxJobs int
	// WorkDir holds each request's temporary repo.
	WorkDir string
	// DeadlineMargin is how long before a request's deadline the agent
	// stops and reports an error, so the report lands in time.
	DeadlineMargin time.Duration
}

// Defaults.
const (
	DefaultListen         = ":8080"
	DefaultMaxDiffBytes   = 200 << 10
	DefaultMaxFiles       = 100
	DefaultMaxPromptBytes = 32 << 10
	DefaultMaxJobs        = 4
	DefaultEffort         = "high"
	DefaultDeadlineMargin = 30 * time.Second
)

// LoadConfig reads the configuration from getenv (os.Getenv):
//
//	CHECK_AGENT_GITSTACK_URL      GitStack's base URL (required)
//	CHECK_AGENT_SIGNING_SECRET    the builder's signing secret (required)
//	CHECK_AGENT_BUILDER_TOKEN     the builder's token (required)
//	ANTHROPIC_API_KEY             the Anthropic API key (required)
//	ANTHROPIC_BASE_URL            another URL for the Anthropic API
//	CHECK_AGENT_LISTEN            listen address (:8080)
//	CHECK_AGENT_MODEL             model (claude-opus-5-5)
//	CHECK_AGENT_EFFORT            effort: low, medium, high, xhigh or max (high)
//	CHECK_AGENT_MAX_DIFF_BYTES    diff bytes sent to the model (204800)
//	CHECK_AGENT_MAX_FILES         files sent to the model (100)
//	CHECK_AGENT_MAX_PROMPT_BYTES  size of a check's prompt file (32768)
//	CHECK_AGENT_MAX_FINDINGS      findings per result, at most 100 (100)
//	CHECK_AGENT_MAX_JOBS          requests run at once (4)
//	CHECK_AGENT_WORK_DIR          where temporary repos go (the system's temp dir)
func LoadConfig(getenv func(string) string) (Config, error) {
	c := Config{
		Listen:         or(getenv("CHECK_AGENT_LISTEN"), DefaultListen),
		GitStackURL:    strings.TrimRight(strings.TrimSpace(getenv("CHECK_AGENT_GITSTACK_URL")), "/"),
		SigningSecret:  strings.TrimSpace(getenv("CHECK_AGENT_SIGNING_SECRET")),
		BuilderToken:   strings.TrimSpace(getenv("CHECK_AGENT_BUILDER_TOKEN")),
		APIKey:         strings.TrimSpace(getenv("ANTHROPIC_API_KEY")),
		ModelBaseURL:   strings.TrimSpace(getenv("ANTHROPIC_BASE_URL")),
		Model:          or(getenv("CHECK_AGENT_MODEL"), DefaultModel),
		Effort:         or(getenv("CHECK_AGENT_EFFORT"), DefaultEffort),
		ModelRetries:   2,
		WorkDir:        or(getenv("CHECK_AGENT_WORK_DIR"), os.TempDir()),
		DeadlineMargin: DefaultDeadlineMargin,
	}
	var errs []error
	for _, n := range []struct {
		env  string
		into *int
		def  int
	}{
		{"CHECK_AGENT_MAX_DIFF_BYTES", &c.MaxDiffBytes, DefaultMaxDiffBytes},
		{"CHECK_AGENT_MAX_FILES", &c.MaxFiles, DefaultMaxFiles},
		{"CHECK_AGENT_MAX_PROMPT_BYTES", &c.MaxPromptBytes, DefaultMaxPromptBytes},
		{"CHECK_AGENT_MAX_FINDINGS", &c.MaxFindings, MaxFindings},
		{"CHECK_AGENT_MAX_JOBS", &c.MaxJobs, DefaultMaxJobs},
	} {
		*n.into = n.def
		if v := strings.TrimSpace(getenv(n.env)); v != "" {
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 {
				errs = append(errs, fmt.Errorf("%s must be a whole number above 0", n.env))
				continue
			}
			*n.into = i
		}
	}
	required := map[string]string{
		"CHECK_AGENT_GITSTACK_URL":   c.GitStackURL,
		"CHECK_AGENT_SIGNING_SECRET": c.SigningSecret,
		"CHECK_AGENT_BUILDER_TOKEN":  c.BuilderToken,
		"ANTHROPIC_API_KEY":          c.APIKey,
	}
	for _, env := range []string{"CHECK_AGENT_GITSTACK_URL", "CHECK_AGENT_SIGNING_SECRET", "CHECK_AGENT_BUILDER_TOKEN", "ANTHROPIC_API_KEY"} {
		if required[env] == "" {
			errs = append(errs, fmt.Errorf("%s is not set", env))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return c, err
	}
	return c, c.validate()
}

// validate checks what LoadConfig cannot default.
func (c Config) validate() error {
	u, err := url.Parse(c.GitStackURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return errors.New("CHECK_AGENT_GITSTACK_URL must be an http or https URL with no credentials")
	}
	switch c.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return errors.New("CHECK_AGENT_EFFORT must be low, medium, high, xhigh or max")
	}
	if c.MaxFindings > MaxFindings {
		return fmt.Errorf("CHECK_AGENT_MAX_FINDINGS is at most %d", MaxFindings)
	}
	return nil
}

func or(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}
