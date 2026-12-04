// Package repoicon turns an uploaded image into the icon a repo stores.
//
// The server never keeps or serves the bytes someone uploaded. Normalize
// decodes them as a raster image (PNG, JPEG, GIF or WebP; never SVG, which
// can carry script), crops the middle square, scales it to at most Size
// pixels a side and encodes a fresh PNG. What comes out is pixels and
// nothing else: no metadata, no second file hidden after the image, no
// markup a browser could be talked into running.
package repoicon

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif"  // decoder
	_ "image/jpeg" // decoder
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decoder
)

const (
	// MaxUploadBytes is the largest image Normalize reads.
	MaxUploadBytes = 1 << 20
	// MaxSide is the widest or tallest image Normalize decodes; checked
	// from the header before any pixel is decoded, so a small file that
	// claims a huge canvas is refused without allocating it.
	MaxSide = 4096
	// Size is the stored icon's side, in pixels, at most.
	Size = 256
)

var (
	// ErrTooLarge refuses an upload over MaxUploadBytes.
	ErrTooLarge = errors.New("the image is larger than 1 MB")
	// ErrUnsupported refuses bytes that are not a PNG, JPEG, GIF or WebP
	// image.
	ErrUnsupported = errors.New("the image must be a PNG, JPEG, GIF or WebP")
	// ErrDimensions refuses an image wider or taller than MaxSide, or
	// with no pixels.
	ErrDimensions = errors.New("the image must be at most 4096 pixels a side")
)

// Normalize returns the icon PNG for an uploaded image.
func Normalize(raw []byte) ([]byte, error) {
	if len(raw) > MaxUploadBytes {
		return nil, ErrTooLarge
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, ErrUnsupported
	}
	switch format {
	case "png", "jpeg", "gif", "webp":
	default:
		return nil, ErrUnsupported
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxSide || cfg.Height > MaxSide {
		return nil, ErrDimensions
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, ErrUnsupported
	}
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	crop := image.Rect(0, 0, side, side).Add(b.Min).Add(image.Pt((b.Dx()-side)/2, (b.Dy()-side)/2))
	out := min(side, Size)
	dst := image.NewNRGBA(image.Rect(0, 0, out, out))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.Transparent), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, draw.Over, nil)
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
