#!/usr/bin/env bash
#
# Subset the vendored woff2 faces in ui/static/fonts in place.
# Not part of the build: the subset files are committed. Rerun it after
# replacing a face with a fresh upstream copy (IBM Plex releases ship the
# full glyph set, about twice the size), or after the UI starts rendering a
# character outside the ranges below. The Inter Tight faces (the public
# site's display face) come from Google Fonts' latin subset, already
# narrower than these ranges, so this leaves them as they are. Rerunning on already-subset files is
# a no-op. Needs fonttools + brotli: runs them via uvx when pyftsubset is
# not on PATH.
#
# Kept: Latin (ASCII, Latin-1, Latin Extended-A/B and Additional, so names
# and code comments in European languages keep the face), general
# punctuation, currency, letterlike symbols, arrows, math operators, and
# geometric shapes, which cover every non-ASCII character the templates
# and widgets render that Plex has a glyph for (middle dot, ellipsis,
# dashes, arrows, the minus sign). The Mono faces also keep box drawing and
# block elements for ASCII-art trees in code and diffs. Dropped: Cyrillic, Greek, and the rest; the browser draws
# those characters from the next font in the stack.

set -euo pipefail

FONT_DIR="${FONT_DIR:-$(cd "$(dirname "$0")/../static/fonts" && pwd)}"

LATIN="U+0000-024F,U+0259,U+02BB-02BC,U+02C6-02DD,U+0300-0308,U+0327,U+1E00-1EFF"
SYMBOLS="U+2000-206F,U+20A0-20CF,U+2100-214F,U+2190-21FF,U+2200-22FF,U+25A0-25FF,U+FEFF,U+FFFD"
MONO_EXTRA="U+2500-259F"

if command -v pyftsubset >/dev/null 2>&1; then
  subset=(pyftsubset)
else
  subset=(uvx --from fonttools --with brotli pyftsubset)
fi

for f in "$FONT_DIR"/*.woff2; do
  ranges="$LATIN,$SYMBOLS"
  case "$(basename "$f")" in
    IBMPlexMono-*) ranges="$ranges,$MONO_EXTRA" ;;
  esac
  before=$(wc -c <"$f" | tr -d ' ')
  "${subset[@]}" "$f" \
    --unicodes="$ranges" \
    --layout-features='*' \
    --flavor=woff2 \
    --output-file="$f.tmp"
  mv "$f.tmp" "$f"
  printf '%-28s %6d -> %6d bytes\n' "$(basename "$f")" "$before" "$(wc -c <"$f" | tr -d ' ')"
done
