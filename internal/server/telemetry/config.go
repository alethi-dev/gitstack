package telemetry

import (
	"fmt"
	"net/url"
	"strings"
)

// Config configures the OTel bootstrap. Token and Host reuse the PostHog
// project credentials; Endpoint overrides the derived host (the vendor
// portability escape hatch), or, with no Token, names a self-host's own
// OTLP collector; Enabled gates the whole package (default off).
type Config struct {
	Enabled    bool
	Token      string  // PostHog project API key (phc_...)
	Host       string  // e.g. https://us.i.posthog.com
	Endpoint   string  // with Token: optional host[:port] override, empty derives from Host; without: the collector's http(s) URL
	SampleRate float64 // trace head-sampling ratio; 1.0 = keep all
	LogLevel   string  // min level for the OTLP log sink; empty → warn
}

// collectorURL is Endpoint as a self-host collector's base URL, without a
// trailing slash: "" when Endpoint is empty, an error when it is not an
// http or https URL with a host.
func (c Config) collectorURL() (string, error) {
	e := strings.TrimSpace(c.Endpoint)
	if e == "" {
		return "", nil
	}
	u, err := url.Parse(e)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("GITSTACK_TELEMETRY_OTLP_ENDPOINT is not an http:// or https:// URL; without a PostHog key it names your OTLP collector, e.g. http://otel-collector:4318")
	}
	return strings.TrimRight(e, "/"), nil
}

// otlpHost returns the host[:port] the OTLP exporters dial: Endpoint when
// set, else Host with its scheme and trailing slash stripped.
func (c Config) otlpHost() string {
	if c.Endpoint != "" {
		return hostOnly(c.Endpoint)
	}
	return hostOnly(c.Host)
}

// hostOnly strips a URL scheme and any path from s, leaving host[:port]. The
// OTLP/HTTP exporters want a bare authority, not a URL. The Config.otlpHost
// accessor that uses this lands with the exporter bootstrap.
func hostOnly(s string) string {
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

// redacted is the collector URL u with any password masked, for the log.
func redacted(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Redacted()
}
