package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestExtractJSON(t *testing.T) {
	for in, want := range map[string]string{
		"Here is the cut:\n```json\n{\"a\":1}\n```\nDone.": `{"a":1}`,
		`{"a":{"b":2}}`: `{"a":{"b":2}}`,
		"no json here":  "",
		"} backwards {": "",
	} {
		if got := extractJSON(in); got != want {
			t.Errorf("extractJSON(%q) = %q, want %q", in, got, want)
		}
	}
}

type reply struct {
	A int `json:"a"`
}

func parseReply(data []byte) (reply, error) {
	var r reply
	err := json.Unmarshal(data, &r)
	return r, err
}

func TestAskRetriesThenSucceeds(t *testing.T) {
	var prompts []string
	run := func(_ context.Context, prompt string) (string, error) {
		prompts = append(prompts, prompt)
		if len(prompts) == 1 {
			return "sorry, not json", nil
		}
		return "```json\n{\"a\":7}\n```", nil
	}
	got, err := Ask(context.Background(), run, "base", parseReply, "test asker")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if got.A != 7 || len(prompts) != 2 {
		t.Fatalf("got %+v after %d calls", got, len(prompts))
	}
	if prompts[0] != "base" || !strings.HasPrefix(prompts[1], "base\n\nIMPORTANT:") {
		t.Fatalf("prompts = %q", prompts)
	}
}

func TestAskGivesUpAfterMaxAttempts(t *testing.T) {
	calls := 0
	run := func(context.Context, string) (string, error) {
		calls++
		return "never json", nil
	}
	_, err := Ask(context.Background(), run, "p", parseReply, "test asker")
	if err == nil || calls != maxAttempts {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if !strings.Contains(err.Error(), "test asker failed after 3 attempts") || !errors.Is(err, errNoJSON) {
		t.Fatalf("error text: %v", err)
	}
}

func TestAskReturnsRunErrorAtOnce(t *testing.T) {
	boom := errors.New("boom")
	calls := 0
	run := func(context.Context, string) (string, error) {
		calls++
		return "", boom
	}
	if _, err := Ask(context.Background(), run, "p", parseReply, "x"); !errors.Is(err, boom) || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}
