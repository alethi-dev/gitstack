package log

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestInitEmitsJSON(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf), WithLevel("info"))
	Info("hello", "k", "v")

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	if rec["msg"] != "hello" || rec["k"] != "v" {
		t.Errorf("missing fields: %v", rec)
	}
	if rec["level"] != "INFO" {
		t.Errorf("level = %v", rec["level"])
	}
}

func TestInitRespectsLevel(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf), WithLevel("warn"))
	Info("filtered")
	if buf.Len() != 0 {
		t.Errorf("info log emitted at warn level: %s", buf.String())
	}
	Warn("kept")
	if buf.Len() == 0 {
		t.Errorf("warn log dropped")
	}
}
