package toolchain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/autostack/agent"
)

// manifestFiles are read (when present) and shown to the model so it can infer
// the toolchain. Kept small and bounded; the directory listing covers the rest.
var manifestFiles = []string{
	"go.mod", "package.json", "Cargo.toml", "Makefile", "makefile", "GNUmakefile",
	"pyproject.toml", "setup.py", "setup.cfg", "tox.ini", "build.gradle", "build.gradle.kts",
	"pom.xml", "Gemfile", "mix.exs", "deno.json", "pnpm-workspace.yaml", "go.work",
	"justfile", "Justfile", "Taskfile.yml", "README.md", "readme.md",
}

// ClaudeResolver asks the on-PATH `claude` CLI (print mode) to infer the repo's
// build/test/format commands, retrying with a stricter reprompt on bad JSON.
type ClaudeResolver struct {
	// run executes one prompt and returns the model's raw reply; defaults to
	// agent.Claude. Injected in tests.
	run agent.Runner
}

func (c ClaudeResolver) Resolve(ctx context.Context, repoDir string) (Spec, error) {
	return agent.Ask(ctx, c.run, buildPrompt(repoContext(repoDir)), parseSpec, "claude toolchain resolver")
}

func parseSpec(data []byte) (Spec, error) {
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return Spec{}, fmt.Errorf("parse toolchain json: %w", err)
	}
	return spec, nil
}

// repoContext renders a bounded description of the repo: the top-level entries
// plus the contents (truncated) of any recognised manifest/build files and the
// names of CI workflow files. It never fails; on read errors it returns what it
// has so the model can still make a best guess.
func repoContext(repoDir string) string {
	var b strings.Builder
	b.WriteString("Top-level entries:\n")
	if entries, err := os.ReadDir(repoDir); err == nil {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	for _, f := range manifestFiles {
		data, err := os.ReadFile(filepath.Join(repoDir, f))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n--- %s ---\n%s\n", f, agent.Truncate(string(data), 2000))
	}
	if wf, err := os.ReadDir(filepath.Join(repoDir, ".github", "workflows")); err == nil && len(wf) > 0 {
		b.WriteString("\nCI workflow files (.github/workflows):\n")
		for _, e := range wf {
			fmt.Fprintf(&b, "- %s\n", e.Name())
		}
	}
	return b.String()
}

func buildPrompt(repoCtx string) string {
	var b strings.Builder
	b.WriteString("You are determining how to build, test, and format a code repository so an automated tool can validate changes to it.\n\n")
	b.WriteString(repoCtx)
	b.WriteString("\nReturn ONLY JSON of the form: ")
	b.WriteString(`{"build":["cmd","arg",...],"test":["cmd",...],"format":["cmd",...]}`)
	b.WriteString("\nRules:\n")
	b.WriteString("- Each value is an argv array (NOT a shell string): e.g. [\"go\",\"build\",\"./...\"], [\"cargo\",\"build\"], [\"npm\",\"run\",\"build\"].\n")
	b.WriteString("- build: compile / type-check the WHOLE project. Use [] if the project has no build/compile step.\n")
	b.WriteString("- test: run the full test suite. Use [] if there is none.\n")
	b.WriteString("- format: rewrite or check formatting in place (e.g. [\"gofmt\",\"-w\",\".\"], [\"cargo\",\"fmt\"], [\"npx\",\"prettier\",\"-w\",\".\"]). Use [] if there is none.\n")
	b.WriteString("- Prefer the project's own canonical commands as evidenced by its manifest/CI files. Commands run from the repository root.\n")
	return b.String()
}
