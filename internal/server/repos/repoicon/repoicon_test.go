package repoicon

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func encodePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeIcon(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, format, err := image.Decode(bytes.NewReader(b))
	if err != nil || format != "png" {
		t.Fatalf("output is not a PNG: format %q, err %v", format, err)
	}
	return img
}

func TestNormalizeCropsAndScales(t *testing.T) {
	for _, tc := range []struct {
		name string
		w, h int
		want int
	}{
		{"wide", 600, 300, Size},
		{"tall", 300, 900, Size},
		{"small square stays its size", 48, 48, 48},
		{"small wide crops to its height", 64, 32, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Normalize(encodePNG(t, tc.w, tc.h))
			if err != nil {
				t.Fatal(err)
			}
			b := decodeIcon(t, out).Bounds()
			if b.Dx() != tc.want || b.Dy() != tc.want {
				t.Fatalf("icon is %dx%d, want %dx%d", b.Dx(), b.Dy(), tc.want, tc.want)
			}
		})
	}
}

func TestNormalizeTakesOtherRasterFormats(t *testing.T) {
	img := image.NewPaletted(image.Rect(0, 0, 40, 40), []color.Color{color.Black, color.White})
	var g bytes.Buffer
	if err := gif.Encode(&g, img, nil); err != nil {
		t.Fatal(err)
	}
	var j bytes.Buffer
	if err := jpeg.Encode(&j, image.NewRGBA(image.Rect(0, 0, 40, 30)), nil); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"gif": g.Bytes(), "jpeg": j.Bytes()} {
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		decodeIcon(t, out)
	}
}

// The stored bytes are a fresh encoding: whatever rode along after the
// image (a script, a second file) is gone.
func TestNormalizeDropsTrailingBytes(t *testing.T) {
	payload := []byte("<script>alert(1)</script>")
	raw := append(encodePNG(t, 32, 32), payload...)
	out, err := Normalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, payload) {
		t.Fatal("the icon kept bytes from after the image")
	}
}

func TestNormalizeRefuses(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	// A PNG header that claims a 100000x1 canvas, with no pixels.
	var huge bytes.Buffer
	if err := png.Encode(&huge, image.NewGray(image.Rect(0, 0, MaxSide+1, 1))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		raw  []byte
		want error
	}{
		{"svg", svg, ErrUnsupported},
		{"html", []byte("<!doctype html><p>hi"), ErrUnsupported},
		{"empty", nil, ErrUnsupported},
		{"too wide", huge.Bytes(), ErrDimensions},
		{"too large", make([]byte, MaxUploadBytes+1), ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Normalize(tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
