// Package cisetup knows which files a CI run's setup reads: the workflow
// and pipeline files, the scripts they run, and the files the setup
// actions and a container build take tool versions from. Changing one
// changes what CI itself does, not only the code it tests.
//
// Two places ask. Auto-revert (internal/server/autorevert) counts a
// land's setup failures as real when the land changed one of them, since
// the land may be what broke setup. A contributor's lane
// (docs/design/2026-11-24-lane-ci-approval.md) warns the maintainer who
// approves its CI, because the run executes the contributor's version of
// them with the repo's CI secrets.
//
// The list is a fixed, small default that fits most repos.
package cisetup

import (
	"slices"
	"strings"
)

// PipelineDirs are the folders whose files define what a CI run does: a
// GitHub Actions workflow and the local actions and scripts it runs, and a
// Buildkite pipeline and its scripts.
var PipelineDirs = []string{".github", ".buildkite"}

// PipelineFiles are the other pipeline files Buildkite's default `pipeline
// upload` looks for, by their path from the repo root.
var PipelineFiles = []string{
	"buildkite.yml", "buildkite.yaml", "buildkite.json",
	"buildkite/pipeline.yml", "buildkite/pipeline.yaml", "buildkite/pipeline.json",
}

// Pipeline reports whether path defines what a CI run does: it is under a
// PipelineDirs folder or is one of PipelineFiles. Tool version files are
// read by setup (Reads) but are not pipelines.
func Pipeline(path string) bool {
	for _, dir := range PipelineDirs {
		if strings.HasPrefix(path, dir+"/") {
			return true
		}
	}
	return slices.Contains(PipelineFiles, path)
}

// Reads reports whether CI setup may read path, so that changing it can
// change or break setup: anything under .github/ (workflows, local
// actions, the scripts they run) or .buildkite/ (a Buildkite pipeline and
// its scripts); the other pipeline files Buildkite's default `pipeline
// upload` looks for (buildkite.yml, buildkite.yaml, buildkite.json at the
// repo root, and buildkite/pipeline.yml, .yaml or .json); and, in any
// folder, the files the setup actions and a container build take versions
// from (go.mod, go.work, .nvmrc, .node-version, .tool-versions,
// package.json, bun.lock, bun.lockb, Dockerfile). go.sum is left out:
// setup reads only go.mod, and a dependency bump during an outage must not
// read as a land breaking setup.
func Reads(path string) bool {
	if Pipeline(path) {
		return true
	}
	base := path[strings.LastIndex(path, "/")+1:]
	switch base {
	case "go.mod", "go.work", ".nvmrc", ".node-version", ".tool-versions",
		"package.json", "bun.lock", "bun.lockb", "Dockerfile":
		return true
	}
	return false
}

// Files are the paths in paths that CI setup may read (Reads), in order.
func Files(paths []string) []string {
	var out []string
	for _, p := range paths {
		if Reads(p) {
			out = append(out, p)
		}
	}
	return out
}
