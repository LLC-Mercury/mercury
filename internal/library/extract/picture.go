package extract

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"strings"
)

// Picture is an image ready to be sent to a model that can see.
type Picture struct {
	MIME string
	Data []byte
}

// ImageFormats lists the picture extensions that can be recognized by a
// vision model. They are accepted only when a library has recognition on.
var ImageFormats = []string{".png", ".jpg", ".jpeg", ".webp", ".gif"}

// IsImage reports whether a file name has a picture extension.
func IsImage(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, f := range ImageFormats {
		if f == ext {
			return true
		}
	}
	return false
}

// SupportedWith is Supported, and also accepts pictures when ocr is true.
func SupportedWith(name string, ocr bool) bool {
	return Supported(name) || (ocr && IsImage(name))
}

// Picture limits.
const (
	// MaxSide is the longest side a picture keeps; larger ones are scaled down.
	MaxSide = 2048
	// maxPixels refuses pictures too large to decode in bounded memory.
	maxPixels = 25_000_000
	// maxPictureBytes is what providers take in one image (Anthropic: 5 MB).
	maxPictureBytes = 5 << 20
	// maxRawWebP is the largest WebP sent as it is: there is no WebP
	// decoder in the standard library, so it cannot be scaled.
	maxRawWebP = 8 << 20
)

// ErrPicture means a picture is damaged, of an unknown type or too large.
var ErrPicture = errors.New("picture cannot be read")

// PreparePicture checks and normalizes a picture file: PNG, JPEG, GIF (its
// first frame) or WebP. Large pictures are scaled down to MaxSide on the
// long side with a box filter; small ones that providers accept are sent
// as they are.
func PreparePicture(data []byte) (Picture, error) {
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		if len(data) > maxRawWebP {
			return Picture{}, fmt.Errorf("%w: WebP picture is larger than %d MB", ErrPicture, maxRawWebP>>20)
		}
		return Picture{MIME: "image/webp", Data: data}, nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Picture{}, fmt.Errorf("%w: %w", ErrPicture, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return Picture{}, fmt.Errorf("%w: %dx%d is too large", ErrPicture, cfg.Width, cfg.Height)
	}
	small := max(cfg.Width, cfg.Height) <= MaxSide && len(data) <= maxPictureBytes
	switch {
	case format == "png" && small:
		return Picture{MIME: "image/png", Data: data}, nil
	case format == "jpeg" && small && !isCMYK(data):
		return Picture{MIME: "image/jpeg", Data: data}, nil
	}
	var img image.Image
	switch format {
	case "png":
		img, err = png.Decode(bytes.NewReader(data))
	case "jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "gif":
		img, err = gif.Decode(bytes.NewReader(data)) // the first frame
	default:
		return Picture{}, fmt.Errorf("%w: unknown format %q", ErrPicture, format)
	}
	if err != nil {
		return Picture{}, fmt.Errorf("%w: %w", ErrPicture, err)
	}
	return encodePicture(img)
}

func isCMYK(data []byte) bool {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return false
	}
	_, ok := img.(*image.CMYK)
	return ok
}

// encodePicture scales img down if needed and encodes it as PNG, or as
// JPEG when the PNG is too big for a provider.
func encodePicture(img image.Image) (Picture, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if long := max(w, h); long > MaxSide {
		nw, nh := max(1, w*MaxSide/long), max(1, h*MaxSide/long)
		img = boxResize(img, nw, nh)
	} else if !opaque(img) {
		img = boxResize(img, w, h) // flattens transparency onto white
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return Picture{}, err
	}
	if buf.Len() <= maxPictureBytes {
		return Picture{MIME: "image/png", Data: buf.Bytes()}, nil
	}
	buf.Reset()
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88}); err != nil {
		return Picture{}, err
	}
	if buf.Len() > maxPictureBytes {
		return Picture{}, fmt.Errorf("%w: still larger than %d MB after scaling", ErrPicture, maxPictureBytes>>20)
	}
	return Picture{MIME: "image/jpeg", Data: buf.Bytes()}, nil
}

func opaque(img image.Image) bool {
	switch m := img.(type) {
	case *image.Gray, *image.Gray16, *image.YCbCr, *image.CMYK:
		return true
	case *image.RGBA:
		return m.Opaque()
	case *image.NRGBA:
		return m.Opaque()
	case *image.Paletted:
		return m.Opaque()
	}
	return false
}

// boxResize scales img to w x h by averaging the source pixels each target
// pixel covers, and composites transparency over white. Averaging suits
// text: thin strokes stay visible instead of being skipped.
func boxResize(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		y0 := b.Min.Y + y*sh/h
		y1 := max(b.Min.Y+(y+1)*sh/h, y0+1)
		for x := 0; x < w; x++ {
			x0 := b.Min.X + x*sw/w
			x1 := max(b.Min.X+(x+1)*sw/w, x0+1)
			var r, g, bl, a, n uint64
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					pr, pg, pb, pa := src.At(xx, yy).RGBA()
					r, g, bl, a, n = r+uint64(pr), g+uint64(pg), bl+uint64(pb), a+uint64(pa), n+1
				}
			}
			// Premultiplied averages; the missing alpha is white.
			white := 0xffff*n - a
			dst.SetRGBA(x, y, color.RGBA{
				R: uint8((r + white) / n >> 8),  //nolint:gosec // the average of 16-bit channels shifted right by 8 fits a byte
				G: uint8((g + white) / n >> 8),  //nolint:gosec // the average of 16-bit channels shifted right by 8 fits a byte
				B: uint8((bl + white) / n >> 8), //nolint:gosec // the average of 16-bit channels shifted right by 8 fits a byte
				A: 0xff,
			})
		}
	}
	return dst
}
