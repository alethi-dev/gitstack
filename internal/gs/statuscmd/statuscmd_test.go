package statuscmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

func plain() *render.Renderer {
	return render.New(&bytes.Buffer{}, render.Options{Plain: true})
}

func verbose() *render.Renderer {
	return render.New(&bytes.Buffer{}, render.Options{Plain: true, Verbose: true})
}

func TestRenderCleanOnReview(t *testing.T) {
	got := renderStatus(plain(), view{
		Branch:      "add-auth",
		ReviewID:    "R3",
		ReviewTotal: 3,
	})
	want := "on add-auth · R3 of 3 · clean\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRenderCollapsesChangesToOneLine(t *testing.T) {
	got := renderStatus(plain(), view{
		Branch:      "add-auth",
		ReviewID:    "R2",
		ReviewTotal: 3,
		PorcelainLines: []string{
			" M auth/password.go",
			"?? TODO.txt",
		},
	})
	want := "on add-auth · R2 of 3 · 2 changed\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRenderVerboseExpandsWorkingTree(t *testing.T) {
	got := renderStatus(verbose(), view{
		Branch:      "add-auth",
		ReviewID:    "R2",
		ReviewTotal: 3,
		PorcelainLines: []string{
			" M auth/password.go",
			"?? TODO.txt",
		},
	})
	want := strings.Join([]string{
		"on add-auth · R2 of 3 · 2 changed",
		" M auth/password.go",
		"?? TODO.txt",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRenderNoReviews(t *testing.T) {
	got := renderStatus(plain(), view{Branch: "add-auth", NoReviews: true})
	want := "on add-auth · no reviews · clean\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRenderNoCommits(t *testing.T) {
	got := renderStatus(plain(), view{Branch: "add-auth", NoCommits: true, NoReviews: true, PorcelainLines: []string{"?? a.txt"}})
	want := "on add-auth · no commits yet · 1 changed\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRenderBranchOnlyWhenHeadOffReview(t *testing.T) {
	got := renderStatus(plain(), view{Branch: "add-auth"})
	want := "on add-auth · clean\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRenderInFlightBanner(t *testing.T) {
	got := renderStatus(plain(), view{
		Branch:      "add-auth",
		ReviewID:    "R2",
		ReviewTotal: 3,
		Banner:      "! rebase in progress at R2\n  next: gs commit --continue   (or 'gs commit --abort' to discard)\n",
	})
	if !strings.HasPrefix(got, "! rebase in progress at R2\n  next: gs commit --continue") {
		t.Fatalf("banner should print first; got %q", got)
	}
	if !strings.Contains(got, "on add-auth · R2 of 3 · clean") {
		t.Fatalf("summary should follow banner; got %q", got)
	}
}

func TestRenderWrongPositionBanner(t *testing.T) {
	got := renderStatus(plain(), view{
		Branch: "add-auth",
		Banner: "! HEAD is not at any review tip - committing here would corrupt the stack\n  next: gs top\n",
	})
	if !strings.HasPrefix(got, "! HEAD is not at any review tip") {
		t.Fatalf("banner should print first; got %q", got)
	}
	if !strings.Contains(got, "on add-auth · clean") {
		t.Fatalf("summary should follow banner; got %q", got)
	}
}
