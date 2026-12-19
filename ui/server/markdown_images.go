package server

import (
	"bytes"
	"context"
	"encoding/xml"
	"image"
	_ "image/gif"  // decoder for image.DecodeConfig
	_ "image/jpeg" // decoder for image.DecodeConfig
	_ "image/png"  // decoder for image.DecodeConfig
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	_ "golang.org/x/image/webp" // decoder for image.DecodeConfig
)

// imageHeadBytes is how much of an image file sizing reads: enough for
// any raster header and for an SVG's root tag behind a typical prolog.
// An image whose size is not in it goes unsized.
const imageHeadBytes = 64 << 10

// markdownImageSize sizes a repository markdown image from the first
// bytes of its file at t's commit. src is the image as the document wrote
// it, relative to baseDir; an absolute URL (a badge on another host) is
// not read, nor is a path outside the repo.
func (t *codeTree) markdownImageSize(ctx context.Context, baseDir, src string) (markdown.ImageSize, bool) {
	u, err := url.Parse(strings.TrimSpace(src))
	if err != nil || u.Scheme != "" || u.Host != "" {
		return markdown.ImageSize{}, false
	}
	path, ok := normalizeRepositoryRelativePath(baseDir, u.Path)
	if !ok || !isImagePath(path) {
		return markdown.ImageSize{}, false
	}
	// The raw endpoint refuses a file past maxBlobBytes, and so does this:
	// the image would not load to fill the box.
	_, rd, err := t.git.OpenBlob(ctx, t.blobRequest(path))
	if err != nil {
		return markdown.ImageSize{}, false
	}
	defer rd.Close()
	head, err := io.ReadAll(io.LimitReader(rd, imageHeadBytes))
	if err != nil {
		return markdown.ImageSize{}, false
	}
	return imageSize(path, head)
}

// imageSize reads an image's size from the head of its file.
func imageSize(path string, head []byte) (markdown.ImageSize, bool) {
	if strings.HasSuffix(strings.ToLower(path), ".svg") {
		return svgSize(head)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(head))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return markdown.ImageSize{}, false
	}
	return markdown.ImageSize{Width: float64(cfg.Width), Height: float64(cfg.Height), Natural: true}, true
}

// svgSize reads an SVG's size from its root element: width and height in
// px (or unitless) are its own size; otherwise the viewBox gives only its
// aspect ratio, as it does for the browser.
func svgSize(head []byte) (markdown.ImageSize, bool) {
	dec := xml.NewDecoder(bytes.NewReader(head))
	for {
		tok, err := dec.Token()
		if err != nil {
			return markdown.ImageSize{}, false
		}
		root, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if root.Name.Local != "svg" {
			return markdown.ImageSize{}, false
		}
		var width, height, viewBox string
		for _, a := range root.Attr {
			switch a.Name.Local {
			case "width":
				width = a.Value
			case "height":
				height = a.Value
			case "viewBox":
				viewBox = a.Value
			}
		}
		w, wok := svgPixels(width)
		h, hok := svgPixels(height)
		if wok && hok {
			return markdown.ImageSize{Width: w, Height: h, Natural: true}, true
		}
		f := strings.FieldsFunc(viewBox, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' })
		if len(f) != 4 {
			return markdown.ImageSize{}, false
		}
		vw, err1 := strconv.ParseFloat(f[2], 64)
		vh, err2 := strconv.ParseFloat(f[3], 64)
		if err1 != nil || err2 != nil || vw <= 0 || vh <= 0 {
			return markdown.ImageSize{}, false
		}
		return markdown.ImageSize{Width: vw, Height: vh}, true
	}
}

// svgPixels parses an SVG length in px or with no unit.
func svgPixels(v string) (float64, bool) {
	v = strings.TrimSuffix(strings.TrimSpace(v), "px")
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
