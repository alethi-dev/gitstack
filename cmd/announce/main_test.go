package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fakePoster struct {
	url   string
	posts []Payload
	err   error
}

func (f *fakePoster) Post(_ context.Context, p Payload) error {
	f.posts = append(f.posts, p)
	return f.err
}

func runTest(t *testing.T, env map[string]string, args ...string) (int, string, string, *fakePoster) {
	t.Helper()
	fake := &fakePoster{}
	old := newWebhookPoster
	newWebhookPoster = func(url string) poster { fake.url = url; return fake }
	t.Cleanup(func() { newWebhookPoster = old })
	var stdout, stderr bytes.Buffer
	code := run(args, func(k string) string { return env[k] }, &stdout, &stderr)
	return code, stdout.String(), stderr.String(), fake
}

func TestRunRelease(t *testing.T) {
	t.Run("missing webhook fails loudly", func(t *testing.T) {
		code, _, stderr, fake := runTest(t, nil, "release", "-version", "0.20.0")
		if code != 1 || !strings.Contains(stderr, "::error::DISCORD_RELEASE_WEBHOOK_URL is not set") || len(fake.posts) != 0 {
			t.Fatalf("code %d, stderr %q, %d posts", code, stderr, len(fake.posts))
		}
	})
	t.Run("dry run prints the payload", func(t *testing.T) {
		code, stdout, _, fake := runTest(t, nil, "release", "-version", "0.20.0", "-dry-run")
		var msgs []Payload
		if code != 0 || json.Unmarshal([]byte(stdout), &msgs) != nil || len(fake.posts) != 0 || len(msgs) != 1 {
			t.Fatalf("code %d, stdout %q", code, stdout)
		}
		p := msgs[0]
		if !strings.Contains(p.Content, "gs 0.20.0") || p.Embeds[0].URL != "https://gitstack.sh/changelog#repo-rename-archive" {
			t.Errorf("payload %+v", p)
		}
		// Links are printed as written, not as & escapes.
		if strings.Contains(stdout, `\u00`) {
			t.Errorf("escaped output: %s", stdout)
		}
	})
	t.Run("posts to the webhook the named variable holds", func(t *testing.T) {
		env := map[string]string{"DISCORD_RELEASE_WEBHOOK_URL": "https://main.example/hook", "PREVIEW": "https://preview.example/hook"}
		code, stdout, _, fake := runTest(t, env, "release", "-version", "0.20.0", "-webhook-env", "PREVIEW")
		if code != 0 || fake.url != "https://preview.example/hook" || len(fake.posts) != 1 || !strings.Contains(stdout, `posted message 1 of 1 to Discord ("Rename and archive repositories")`) {
			t.Fatalf("code %d, url %q, %d posts, stdout %q", code, fake.url, len(fake.posts), stdout)
		}
	})
	t.Run("a failed post fails", func(t *testing.T) {
		fakeErr := &fakePoster{err: errors.New("the webhook answered 401")}
		old := newWebhookPoster
		newWebhookPoster = func(string) poster { return fakeErr }
		t.Cleanup(func() { newWebhookPoster = old })
		var stdout, stderr bytes.Buffer
		code := run([]string{"release", "-version", "0.20.0"}, func(string) string { return "https://x.example/hook" }, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "::error::posting") {
			t.Fatalf("code %d, stderr %q", code, stderr.String())
		}
	})
	t.Run("a bad version is refused", func(t *testing.T) {
		if code, _, _, _ := runTest(t, nil, "release", "-version", "v0.20.0", "-dry-run"); code != 2 {
			t.Fatalf("code %d", code)
		}
	})
}

func TestRunDeployWithoutPrevious(t *testing.T) {
	env := map[string]string{"DISCORD_RELEASE_WEBHOOK_URL": "https://x.example/hook"}
	code, stdout, _, fake := runTest(t, env, "deploy", "-from", "")
	if code != 0 || len(fake.posts) != 0 || !strings.Contains(stdout, "not posting") {
		t.Fatalf("code %d, stdout %q, %d posts", code, stdout, len(fake.posts))
	}
	// The missing secret shows even when there is nothing to post.
	if code, _, _, _ := runTest(t, nil, "deploy", "-from", ""); code != 1 {
		t.Fatalf("missing webhook: code %d", code)
	}
}

// Messages go out one after another; a failure stops the rest and says
// which were posted.
func TestDeliverStopsAtFailure(t *testing.T) {
	fake := &countingPoster{failAt: 2}
	old := newWebhookPoster
	newWebhookPoster = func(string) poster { return fake }
	t.Cleanup(func() { newWebhookPoster = old })
	msgs := []Payload{{Content: "one"}, {Embeds: []Embed{{Title: "two"}}}, {Embeds: []Embed{{Title: "three"}}}}
	var stdout, stderr bytes.Buffer
	code := deliver(options{}, "https://x.example/hook", msgs, &stdout, &stderr)
	if code != 1 || fake.calls != 2 || !strings.Contains(stderr.String(), `message 2 of 3 to Discord ("two")`) || !strings.Contains(stderr.String(), "message 1 was posted") {
		t.Fatalf("code %d, %d calls, stderr %q", code, fake.calls, stderr.String())
	}
}

type countingPoster struct {
	calls, failAt int
}

func (c *countingPoster) Post(context.Context, Payload) error {
	c.calls++
	if c.calls == c.failAt {
		return errors.New("the webhook answered 500")
	}
	return nil
}
