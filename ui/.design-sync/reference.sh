#!/bin/sh
# Copies the design kit's rendered cards into the converter output as
# reference/*.html, linked to the bundle's own styles.css (so each card also
# proves the shipped CSS renders the real markup). Run from ui/ after every
# converter or driver run: those wipe ./ds-bundle.
#
#   sh .design-sync/reference.sh [kit-dir] [bundle-dir]
set -eu
kit=${1:-.design-sync/.cache/kit}
out=${2:-./ds-bundle}
[ -d "$kit/previews" ] || { echo "no $kit/previews: run mage design kit ui/.design-sync/.cache/kit" >&2; exit 1; }
[ -f "$out/styles.css" ] || { echo "no $out/styles.css: run the converter first" >&2; exit 1; }
rm -rf "$out/reference"
mkdir -p "$out/reference"
cp "$kit/css/kit.css" "$out/reference/kit.css"
for f in "$kit"/previews/*.html; do
  # The served sheets all live in styles.css's import closure; keep one
  # link to it in place of the first, drop the others, and point kit.css
  # at its copy next to the card.
  awk '
    /<link rel="stylesheet" href="\.\.\/css\/kit\.css">/ { print "<link rel=\"stylesheet\" href=\"kit.css\">"; next }
    /<link rel="stylesheet" href="\.\.\/css\/[a-z]+\.css">/ { if (!done) { print "<link rel=\"stylesheet\" href=\"../styles.css\">"; done = 1 }; next }
    { print }
  ' "$f" >"$out/reference/$(basename "$f")"
done
echo "reference: $(ls "$out"/reference/*.html | wc -l | tr -d ' ') cards"
