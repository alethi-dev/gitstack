package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func intAttr(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func floatAttr(k string, v float64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v}}}
}

func TestCollectorKeepsTheSpansTheReportReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans.jsonl")
	col, err := newCollector(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(col)
	defer srv.Close()

	start := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	trace := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	req := &collectortrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
			{
				TraceId: trace, SpanId: []byte{1}, Name: "POST /{ns}/{name}.git/git-receive-pack",
				StartTimeUnixNano: uint64(start.UnixNano()),
				EndTimeUnixNano:   uint64(start.Add(40 * time.Millisecond).UnixNano()),
				Attributes: []*commonpb.KeyValue{
					strAttr("http.route", "/{ns}/{name}.git/git-receive-pack"),
					intAttr("http.response.status_code", 200),
					intAttr("gs.pg.count", 7), floatAttr("gs.pg.ms", 4.25),
					intAttr("gs.git.count", 2),
				},
			},
			{TraceId: trace, SpanId: []byte{2}, ParentSpanId: []byte{1}, Name: spanPostReceive,
				Attributes: []*commonpb.KeyValue{intAttr("gs.pg.count", 11)}},
			{TraceId: trace, SpanId: []byte{3}, ParentSpanId: []byte{1}, Name: "pg.select repo_state",
				Attributes: []*commonpb.KeyValue{strAttr("db.pool", "refs")}},
			{TraceId: trace, SpanId: []byte{4}, ParentSpanId: []byte{1}, Name: "storage.sync",
				Attributes: []*commonpb.KeyValue{{Key: "current", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}}}},
			{TraceId: trace, SpanId: []byte{5}, ParentSpanId: []byte{4}, Name: "bucket.get"},
			{TraceId: trace, SpanId: []byte{6}, ParentSpanId: []byte{1}, Name: "land.plan"}, // not kept
		}}},
	}}}
	body, _ := proto.Marshal(req)
	resp, err := http.Post(srv.URL+"/i/v1/traces", "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("traces: %s", resp.Status)
	}
	for _, p := range []string{"/i/v1/metrics", "/i/v1/logs", "/batch/"} {
		resp, err := http.Post(srv.URL+p, "application/json", bytes.NewReader([]byte("{}")))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s", p, resp.Status)
		}
	}
	if err := col.Close(); err != nil {
		t.Fatal(err)
	}

	spans, err := readSpans(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 5 {
		t.Fatalf("kept %d spans, want the root, the hook, the storage step, the round trip and the bucket call: %+v", len(spans), spans)
	}
	root, hook, pg, sync, bucket := spans[0], spans[1], spans[2], spans[3], spans[4]
	if !root.Root || root.Route != "/{ns}/{name}.git/git-receive-pack" || root.Status != 200 ||
		root.PG != 7 || root.PGMs != 4.25 || root.Git != 2 || root.ms() != 40 {
		t.Fatalf("root span = %+v", root)
	}
	if hook.Root || hook.Name != spanPostReceive || hook.PG != 11 || hook.TraceID != root.TraceID || hook.ParentID != root.SpanID {
		t.Fatalf("hook span = %+v", hook)
	}
	if pg.Pool != "refs" || !sync.Current || bucket.ParentID != sync.SpanID {
		t.Fatalf("round trip %+v, sync %+v, bucket call %+v", pg, sync, bucket)
	}
}
