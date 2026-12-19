#!/usr/bin/env bash
#
# Enforce per-chunk gzipped-size budgets for the UI bundle.
# Invoked as part of `mage ui:build`.
#
# Inputs:
#   ui/static/dist/.vite/manifest.json  (vite's manifest; run `bun run build` first)
#
# Behavior:
#   - Exit 1 if the manifest, a budgeted entry, or its file is missing.
#   - For each (widget, budget), look up the manifest entry, gzip
#     the file, compare against the budget.
#   - Exit 1 if any chunk exceeds its budget.

set -euo pipefail

DIST_DIR="${DIST_DIR:-ui/static/dist}"
MANIFEST="$DIST_DIR/.vite/manifest.json"

# Each entry: "<source-key>:<max-gzipped-bytes>:<human-name>". A source key
# may name a lazy (dynamically imported) chunk as well as an entry.
BUDGETS=(
  # 26624: +1KiB for a public repo's moderation on comments (Hide and
  # Unhide, Block and Unblock, the folded "Hidden" row): 26,158B with it.
  # 27136: the hooks for findings on the diff (a finding's row under its
  # line, a file's findings outside the diff at its head, "Not in diff")
  # and loading their chunk (26,897B with them).
  # 28672: loading placeholders sized from the file's line counts, the
  # fetcher's visible and background lanes, and the background prefetch
  # of the rest of the review (28,301B with them).
  "widgets/diff-viewer/index.ts:28672:diff-viewer"
  # Findings on the diff: their rows, Dismiss in place and Restore, loaded
  # only for a review whose checks found something (2,563B).
  "widgets/diff-viewer/findings.tsx:3072:findings"
  # 9216: +256B over the original 8KiB for the Land menu's Run CI action,
  # then +768B for the bar's CI status line and its Run CI button. The
  # confirm steps and strategy pickers moved to the lazy chunk below
  # (9242B -> 8094B), which is where the headroom went, not the budget.
  # 12800: the bar's status button (12,392B with it): the gate model, its
  # popover of people and required and optional checks, the SVG tiles,
  # the owner's stack menu and the Revert button. The LGTM chip, checks
  # pill, ··· menu and land status line it replaced came out. 13568: the
  # owner bypass section in its popover (13,237B with it). 13824: the
  # checks row's Run checks action (13,693B with it). 14080: Land as
  # owner, the action for a review no one else can approve, and its
  # checks_started answer (13,950B with it). 14592: Approve and Request
  # changes on a PR-synced review, with the PR menu and the viewer's
  # review status (14,460B with them). 15360: the reviewer's LGTM menu
  # (Withdraw LGTM on "You gave LGTM") and LGTM all for the stack
  # (15,065B with them). 15872: contributor lanes, a lane's land that
  # starts its checks, the non-member's uncounted LGTM and the "Waiting on
  # CLA" status with its popover row (15,484B with them). 16128: the
  # land's expected_tips and its stale_tip banner (15,962B with them).
  # 17408: approving CI on a contributor's lane, Approve CI with its CI
  # files warning and card, Cancel CI, and the lane's CI status lines
  # (17,377B with them). 17664: the "Open patch N" link when Approve CI or
  # Land finds the review moved (17,572B with it). 17920: Re-run CI on an
  # approved lane tip whose checks failed (17,678B with it). 18176: the
  # review header's status chip, stamped from the bar's status (18,011B
  # with it). 18432: the chip's state words, stamped on the header and the
  # sticky strip (18,189B with them). 12,450B once the land gates model and
  # popover moved to the land-gates chunk below, shared with the stack
  # overview's status cards.
  "widgets/action-panel/index.ts:18432:action-panel"
  # The action panel's confirm steps (Land, Abandon, Merge PR, Close PR),
  # loaded on the first click that opens one: 1756B when split out; 2708B
  # with the Revert step's "Revert up to" picker; 2836B with Request
  # changes.
  "widgets/action-panel/confirms.tsx:2944:ap-confirms"
  "widgets/live-patchsets/index.ts:4096:live-patchsets"
  "widgets/review-signals/index.ts:4096:review-signals"
  # The stack overview's status cards: 735B when it landed, the gates
  # themselves living in the land-gates chunk.
  "widgets/stack-overview/index.ts:2048:stack-overview"
  # The public site's islands: the site search (2.9KB as a modal, 5.2KB as
  # the console-style popup with filter chips, grouped rows and key hints),
  # its lazy MiniSearch chunk loaded on first open, and the blog minimap.
  "widgets/site-search/index.ts:6144:site-search"
  "node_modules/minisearch/dist/es/index.js:8192:minisearch"
  "widgets/site-minimap/index.ts:4096:site-minimap"
  # The homepage hero's review page: 5.5KB when it landed.
  "widgets/home-review/index.ts:6656:home-review"
  # The profile contribution chart with its streak and pattern cards: 9.1KB
  # when it landed (grid, labels, timeline strip and side cards), 9.9KB with
  # the collapse toggle and the comeback breaks, 11.4KB with the collapsed
  # bar (mini grid, year stats) and its morph, 11.9KB (12,155B) once the
  # grids drew their cells as paths and the mount skipped Intl and forced
  # layout: worth the bytes for a mount and hover with no long tasks.
  # 13.3KB (13,664B) with the Activity | Commits switch: a model and a
  # drawing per mode, the noun control, its re-tint and one-time hint, and
  # the stricter gold rule.
  "widgets/contribution-chart/index.ts:14080:contribution-chart"
)
# The shared chunk: 10.0KB (10,206B) before R3590, 10.1KB (10,305B) once the
# mutation layers shared one error parser and the ApiError/MutationResult
# types. The move made the whole bundle 99B smaller; the bytes left the
# action-panel, diff-viewer and site-search chunks.
SHARED_BUDGET=10752
# The land-gates chunk (vite.config.ts manualChunks): the review bar's status
# model and its gates popover, 6,810B when it split out of action-panel.
# 11,803B with the policy.star popover: the verdict and its need rows, the
# ready line's row, errored checks with Rerun, advisory checks, findings and
# the Not requested runs. 12,757B once the reviewer rows said one state
# word each, with the detail behind it, and Ask again. 13,494B once a
# group's LGTM need listed only the people who can meet it.
LAND_GATES_BUDGET=13824

if [ ! -f "$MANIFEST" ]; then
  echo "check-bundle-budgets: $MANIFEST not found; run 'bun run build' in ui/ first" >&2
  exit 1
fi

require_jq() {
  if ! command -v jq >/dev/null 2>&1; then
    echo "check-bundle-budgets: jq is required but not installed" >&2
    exit 2
  fi
}
require_jq

fail=0
checked=0

check_chunk() {
  local file="$1" budget="$2" name="$3"
  if [ ! -f "$file" ]; then
    printf '  [FAIL] %-18s missing on disk (%s)\n' "$name" "$file"
    fail=1
    return 0
  fi
  local size
  size=$(gzip -9 -c <"$file" | wc -c | tr -d ' ')
  checked=$((checked + 1))
  if [ "$size" -gt "$budget" ]; then
    printf '  [FAIL] %-18s %s gzip=%dB > budget=%dB\n' \
      "$name" "$file" "$size" "$budget"
    fail=1
  else
    printf '  [ok]   %-18s %s gzip=%dB <= budget=%dB\n' \
      "$name" "$file" "$size" "$budget"
  fi
}

for spec in "${BUDGETS[@]}"; do
  key="${spec%%:*}"
  rest="${spec#*:}"
  budget="${rest%%:*}"
  name="${rest#*:}"
  file=$(jq -r --arg k "$key" '.[$k].file // empty' "$MANIFEST")
  if [ -z "$file" ]; then
    printf '  [FAIL] %-18s not in manifest (%s)\n' "$name" "$key"
    fail=1
    continue
  fi
  check_chunk "$DIST_DIR/$file" "$budget" "$name"
done

# check_named_chunk budgets a manualChunks chunk, which has no source key:
# by its file name.
check_named_chunk() {
  local name="$1" budget="$2" files
  files=$(jq -r --arg re "^chunks/$name-.*\\.js$" '
    .. | objects | select(.file? != null) | .file | select(test($re))
  ' "$MANIFEST" | sort -u)
  if [ -z "$files" ]; then
    printf '  [FAIL] %-18s no %s chunk in manifest\n' "$name" "$name"
    fail=1
    return 0
  fi
  while IFS= read -r f; do
    check_chunk "$DIST_DIR/$f" "$budget" "$name"
  done <<<"$files"
}
check_named_chunk shared "$SHARED_BUDGET"
check_named_chunk land-gates "$LAND_GATES_BUDGET"

if [ "$fail" -ne 0 ]; then
  echo "check-bundle-budgets: one or more chunks are missing or over budget" >&2
  exit 1
fi

echo "check-bundle-budgets: $checked chunk(s) checked, all within budget"
