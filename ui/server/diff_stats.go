package server

import (
	"context"
	"path"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

const largeDiffAutoCollapseLines = 800

type classifiedLineStats struct {
	added    int
	modified int
	removed  int
}

func classifyLineStats(status string, rawAdded, rawRemoved int) classifiedLineStats {
	switch status {
	case "A", "C":
		return classifiedLineStats{added: rawAdded}
	case "D":
		return classifiedLineStats{removed: rawRemoved}
	default:
		modified := min(rawAdded, rawRemoved)
		return classifiedLineStats{
			added:    rawAdded - modified,
			modified: modified,
			removed:  rawRemoved - modified,
		}
	}
}

func applyDiffRowMetadata(row *components.FileListRow) {
	discounted, collapse, reason := diffNoiseClassification(
		row.Path,
		row.AddedLines+row.ModifiedLines+row.RemovedLines,
	)
	row.DiscountedForSummary = discounted
	row.AutoCollapse = collapse
	row.AutoCollapseReason = reason
}

func diffNoiseClassification(filePath string, changedLines int) (discounted, collapse bool, reason string) {
	lower := strings.ToLower(filePath)
	base := path.Base(lower)

	switch {
	case isLockFile(base):
		return true, true, "lock file"
	case isDependencyManifest(base):
		return true, true, "dependency manifest"
	case isStateArtifact(base):
		return true, true, "state file"
	case isGeneratedArtifact(lower, base):
		return true, true, "generated"
	case changedLines >= largeDiffAutoCollapseLines:
		return false, true, "large diff"
	default:
		return false, false, ""
	}
}

// isDependencyManifest reports a hand-edited dependency list whose churn is
// mostly version bumps.
func isDependencyManifest(base string) bool {
	return base == "package.json"
}

// isLockFile reports a tool-written dependency lock or checksum file.
func isLockFile(base string) bool {
	switch base {
	case "package-lock.json",
		"npm-shrinkwrap.json",
		"yarn.lock",
		"pnpm-lock.yaml",
		"bun.lock",
		"go.sum",
		"cargo.lock",
		"composer.lock",
		"gemfile.lock",
		"pipfile.lock",
		"poetry.lock",
		"pdm.lock",
		".terraform.lock.hcl":
		return true
	default:
		return false
	}
}

// isStateArtifact reports a tool-written infrastructure state file.
func isStateArtifact(base string) bool {
	return strings.HasSuffix(base, ".tfstate") || strings.HasSuffix(base, ".tfstate.backup")
}

func isGeneratedArtifact(lower, base string) bool {
	generatedDirs := []string{
		"/node_modules/",
		"/vendor/",
		"/dist/",
		"/build/",
		"/coverage/",
		"/__snapshots__/",
		"/.next/",
		"/target/",
	}
	for _, dir := range generatedDirs {
		if strings.Contains("/"+lower, dir) {
			return true
		}
	}

	generatedSuffixes := []string{
		"_templ.go",
		".pb.go",
		".pb.gw.go",
		".gen.go",
		".generated.go",
		".generated.ts",
		".generated.tsx",
		".generated.js",
		".generated.jsx",
		".min.js",
		".min.css",
		".snap",
	}
	for _, suffix := range generatedSuffixes {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}

func summarizeFileRows(rows []components.FileListRow, include func(components.FileListRow) bool) views.ReviewLineSummary {
	var out views.ReviewLineSummary
	for _, row := range rows {
		if include != nil && !include(row) {
			continue
		}
		out.Added += row.AddedLines
		out.Modified += row.ModifiedLines
		out.Removed += row.RemovedLines
		out.Files++
	}
	return out
}

func allReviewLineSummary(rows []components.FileListRow) views.ReviewLineSummary {
	return summarizeFileRows(rows, nil)
}

func codeReviewLineSummary(rows []components.FileListRow) views.ReviewLineSummary {
	return summarizeFileRows(rows, func(row components.FileListRow) bool {
		return !row.DiscountedForSummary
	})
}

// noiseFiles lists the rows the code count leaves out, with their kind and
// changed-line count, for the plain-words "N lines in generated files" part
// of a size summary.
func noiseFiles(rows []components.FileListRow) []views.ReviewNoiseFile {
	var out []views.ReviewNoiseFile
	for _, row := range rows {
		if !row.DiscountedForSummary {
			continue
		}
		out = append(out, views.ReviewNoiseFile{
			Path:  row.Path,
			Kind:  row.AutoCollapseReason,
			Lines: row.AddedLines + row.ModifiedLines + row.RemovedLines,
		})
	}
	return out
}

func attachStackDiffSummary(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, baseSHA, tipSHA, baseBranch string, row *views.OpenReviewRow) {
	diffRows, err := computeFileList(ctx, diffs, repo, baseSHA, tipSHA, baseBranch, nil)
	if err != nil {
		return
	}
	row.DiffSummary = allReviewLineSummary(diffRows)
	row.CodeDiffSummary = codeReviewLineSummary(diffRows)
	row.NoiseFiles = noiseFiles(diffRows)
}
