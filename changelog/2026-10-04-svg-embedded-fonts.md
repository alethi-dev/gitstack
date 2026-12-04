---
title: SVGs with embedded fonts now render
date: 2026-10-04
summary: SVGs that embed their own font, like Excalidraw exports, now render in review diff previews, READMEs, and the file viewer.
surface: web
fix: true
quiet: true
---

Some drawing tools, Excalidraw among them, put the font an SVG uses inside
the file itself. GitStack's SVG safety check treated that embedded font as an
outside link, so those images did not render in review diff previews,
READMEs, or the file viewer.

Fonts and raster images embedded in the file are now allowed, and the SVG
renders with its own font. Links to anything outside the file are still
blocked.
