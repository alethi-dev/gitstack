package main

import (
	"bufio"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// The server's span names for a push's hooks (internal/server/hooks/socket).
const (
	spanPreReceive  = "hook.pre_receive"
	spanPostReceive = "hook.post_receive"
)

// Prefixes of the child spans the collector keeps besides the hooks: the
// storage core's steps (internal/storage/repocache), each Postgres round
// trip (internal/storage/pgtrace) and each bucket call
// (internal/storage/objstore's Counted), so the report can say which
// step made which round trips.
const (
	prefixStorage = "storage."
	prefixPG      = "pg."
	prefixBucket  = "bucket."
)

// span is one span the collector keeps: a root span (a request, or
// background work), a hook span, with the totals the server puts on it
// (internal/server/tracing/totals.go), or a storage step, Postgres round
// trip or bucket call under one.
type span struct {
	TraceID  string    `json:"trace_id"`
	SpanID   string    `json:"span_id,omitempty"`
	ParentID string    `json:"parent_id,omitempty"`
	Name     string    `json:"name"`
	Root     bool      `json:"root"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Route    string    `json:"route,omitempty"`
	Status   int64     `json:"status,omitempty"`
	PG       int64     `json:"pg"`
	PGMs     float64   `json:"pg_ms"`
	Git      int64     `json:"git"`
	Bucket   int64     `json:"bucket,omitempty"`
	BucketMs float64   `json:"bucket_ms,omitempty"`
	// Pool is a Postgres round trip's pool: "refs" for the storage core's
	// ref tables.
	Pool string `json:"pool,omitempty"`
	// Current is a storage.sync's answer: the cache was at the truth's
	// version, so the sync fetched nothing.
	Current bool `json:"current,omitempty"`
}

func (s span) ms() float64 { return float64(s.End.Sub(s.Start).Microseconds()) / 1000 }

// collector is an OTLP/HTTP endpoint for a server pointed at it with
// GITSTACK_TELEMETRY_OTLP_ENDPOINT. It appends the spans it keeps to a
// JSON lines file and answers 200 on every other path (metrics, logs,
// PostHog events), so the server never logs export errors.
type collector struct {
	mu  sync.Mutex
	out *bufio.Writer
	f   *os.File
}

func newCollector(path string) (*collector, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &collector{f: f, out: bufio.NewWriter(f)}, nil
}

func (c *collector) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.out.Flush(); err != nil {
		_ = c.f.Close()
		return err
	}
	return c.f.Close()
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/i/v1/traces" {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		return
	}
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer zr.Close()
		body = zr
	}
	b, err := io.ReadAll(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req collectortrace.ExportTraceServiceRequest
	if err := proto.Unmarshal(b, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := c.write(keptSpans(&req)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp, _ := proto.Marshal(&collectortrace.ExportTraceServiceResponse{})
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(resp)
}

func (c *collector) write(spans []span) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range spans {
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if _, err := c.out.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	return c.out.Flush()
}

// kept reports whether the collector keeps a span named name.
func kept(name string, root bool) bool {
	return root || name == spanPreReceive || name == spanPostReceive ||
		strings.HasPrefix(name, prefixStorage) || strings.HasPrefix(name, prefixPG) || strings.HasPrefix(name, prefixBucket)
}

// keptSpans picks the spans the collector keeps out of an export.
func keptSpans(req *collectortrace.ExportTraceServiceRequest) []span {
	var out []span
	for _, rs := range req.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				root := len(s.GetParentSpanId()) == 0
				if !kept(s.GetName(), root) {
					continue
				}
				out = append(out, fromProto(s, root))
			}
		}
	}
	return out
}

func fromProto(s *tracepb.Span, root bool) span {
	out := span{
		TraceID:  hex.EncodeToString(s.GetTraceId()),
		SpanID:   hex.EncodeToString(s.GetSpanId()),
		ParentID: hex.EncodeToString(s.GetParentSpanId()),
		Name:     s.GetName(),
		Root:     root,
		Start:    time.Unix(0, int64(s.GetStartTimeUnixNano())),
		End:      time.Unix(0, int64(s.GetEndTimeUnixNano())),
	}
	for _, kv := range s.GetAttributes() {
		v := kv.GetValue()
		switch kv.GetKey() {
		case "http.route":
			out.Route = v.GetStringValue()
		case "http.response.status_code":
			out.Status = intValue(v)
		case "gs.pg.count":
			out.PG = intValue(v)
		case "gs.pg.ms":
			out.PGMs = v.GetDoubleValue()
		case "gs.git.count":
			out.Git = intValue(v)
		case "gs.bucket.count":
			out.Bucket = intValue(v)
		case "gs.bucket.ms":
			out.BucketMs = v.GetDoubleValue()
		case "db.pool":
			out.Pool = v.GetStringValue()
		case "current":
			out.Current = v.GetBoolValue()
		}
	}
	return out
}

func intValue(v *commonpb.AnyValue) int64 {
	if d, ok := v.GetValue().(*commonpb.AnyValue_DoubleValue); ok {
		return int64(d.DoubleValue)
	}
	return v.GetIntValue()
}

// readSpans reads a collector's file.
func readSpans(path string) ([]span, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []span
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var s span
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, sc.Err()
}
