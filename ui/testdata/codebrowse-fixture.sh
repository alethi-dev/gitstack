#!/usr/bin/env bash
# codebrowse-fixture.sh — seed a bare repo with a known tree for the
# code-browse handler/loader tests.
#
# Usage: codebrowse-fixture.sh <bare-repo-path>
# Result: <bare-repo-path> is a bare repo with one commit on `main`:
#   README.md
#   src/foo.go
#   src/bar/baz.go
set -euo pipefail
target="${1:?usage: $0 <bare-repo-path>}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

git init --quiet --bare "$target"
git -C "$work" init --quiet -b main
git -C "$work" config user.email test@example.com
git -C "$work" config user.name Test

mkdir -p "$work/src/bar"
printf '# fixture\n' > "$work/README.md"
printf 'package foo\n\nfunc Foo() string { return "foo" }\n' > "$work/src/foo.go"
printf 'package bar\n\nfunc Baz() int { return 42 }\n' > "$work/src/bar/baz.go"

git -C "$work" add .
git -C "$work" commit --quiet -m "initial fixture"
git -C "$work" push --quiet "$target" main

git -C "$work" checkout --quiet -b docs
rm -rf "$work/src"
mkdir -p "$work/docs"
printf '# fixture docs\n' > "$work/README.md"
printf 'docs only\n' > "$work/docs/guide.txt"
git -C "$work" add -A
git -C "$work" commit --quiet -m "docs branch"
git -C "$work" push --quiet "$target" docs
