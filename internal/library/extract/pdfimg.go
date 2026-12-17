package extract

import (
	"bytes"
	"fmt"
	"image"
	"io"
	"sort"
	"sync"

	"github.com/ledongthuc/pdf"
)

// Pictures a scanned PDF page is made of. There is no rasterizer here, so
// a page is recognized from the images embedded in it: JPEG streams
// (DCTDecode) are taken as they are, and Flate-compressed 8-bit RGB or gray
// images are rebuilt and encoded as PNG. Other encodings (CCITT fax, JBIG2,
// JPEG 2000, indexed colour) are skipped, and a page with nothing usable
// keeps its empty-page status.
const (
	maxPagePictures = 4  // pictures taken from one page
	minPictureSide  = 32 // smaller images are rules, logos and bullets
)

type pdfPictures struct {
	mu   sync.Mutex // the PDF reader is not safe for concurrent use
	r    *pdf.Reader
	data []byte
	jpgs []span // JPEG streams found in the file, scanned once
	seen bool
}

type span struct{ from, to int }

// pictures returns the usable pictures of one page, or none.
func (pp *pdfPictures) pictures(page int) (out []Picture, err error) {
	pp.mu.Lock()
	defer pp.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("%w: %v", ErrPicture, r)
		}
	}()
	p := pp.r.Page(page)
	if p.V.IsNull() {
		return nil, nil
	}
	xo := p.Resources().Key("XObject")
	names := xo.Keys()
	sort.Strings(names)
	for _, name := range names {
		if len(out) >= maxPagePictures {
			break
		}
		x := xo.Key(name)
		if x.Key("Subtype").Name() != "Image" {
			continue
		}
		pic, err := pp.picture(x)
		if err != nil || pic.Data == nil {
			continue
		}
		out = append(out, pic)
	}
	return out, nil
}

func filters(x pdf.Value) []string {
	f := x.Key("Filter")
	switch f.Kind() {
	case pdf.Name:
		return []string{f.Name()}
	case pdf.Array:
		var out []string
		for i := 0; i < f.Len(); i++ {
			out = append(out, f.Index(i).Name())
		}
		return out
	}
	return nil
}

func (pp *pdfPictures) picture(x pdf.Value) (Picture, error) {
	w, h := int(x.Key("Width").Int64()), int(x.Key("Height").Int64())
	if w < minPictureSide || h < minPictureSide || w*h > maxPixels {
		return Picture{}, nil
	}
	if x.Key("ImageMask").Bool() {
		return Picture{}, nil
	}
	fs := filters(x)
	switch {
	case len(fs) == 1 && fs[0] == "DCTDecode":
		raw := pp.rawJPEG(int(x.Key("Length").Int64()), w, h)
		if raw == nil {
			return Picture{}, nil
		}
		return PreparePicture(raw)
	case len(fs) == 1 && fs[0] == "FlateDecode":
		return flatePicture(x, w, h)
	}
	return Picture{}, nil
}

// flatePicture rebuilds an 8-bit gray or RGB image from its decoded stream.
func flatePicture(x pdf.Value, w, h int) (Picture, error) {
	if x.Key("BitsPerComponent").Int64() != 8 {
		return Picture{}, nil
	}
	n := colorComponents(x.Key("ColorSpace"))
	if n != 1 && n != 3 {
		return Picture{}, nil
	}
	buf := make([]byte, w*h*n)
	rd := x.Reader()
	defer func() { _ = rd.Close() }()
	if _, err := io.ReadFull(rd, buf); err != nil {
		return Picture{}, err
	}
	b := image.Rect(0, 0, w, h)
	var img image.Image
	if n == 1 {
		img = &image.Gray{Pix: buf, Stride: w, Rect: b}
	} else {
		pix := make([]byte, w*h*4)
		for i, j := 0, 0; i < len(buf); i, j = i+3, j+4 {
			pix[j], pix[j+1], pix[j+2], pix[j+3] = buf[i], buf[i+1], buf[i+2], 0xff
		}
		img = &image.RGBA{Pix: pix, Stride: w * 4, Rect: b}
	}
	return encodePicture(img)
}

// colorComponents is 1 for gray, 3 for RGB (also as ICC-based or calibrated
// spaces), and 0 for anything else.
func colorComponents(cs pdf.Value) int {
	switch cs.Kind() {
	case pdf.Name:
		switch cs.Name() {
		case "DeviceGray", "CalGray", "G":
			return 1
		case "DeviceRGB", "CalRGB", "RGB":
			return 3
		}
	case pdf.Array:
		switch cs.Index(0).Name() {
		case "ICCBased":
			return map[int64]int{1: 1, 3: 3}[cs.Index(1).Key("N").Int64()]
		case "CalGray":
			return 1
		case "CalRGB":
			return 3
		}
	}
	return 0
}

// rawJPEG finds the bytes of a DCT-encoded image in the file. The PDF
// reader cannot hand out undecoded streams, so JPEG streams are located by
// their signature and matched to the image dictionary by length and size.
func (pp *pdfPictures) rawJPEG(length, w, h int) []byte {
	if !pp.seen {
		pp.seen = true
		d := pp.data
		for i := 0; i+6 < len(d); {
			k := bytes.Index(d[i:], []byte("stream"))
			if k < 0 {
				break
			}
			at := i + k
			i = at + 6
			if at >= 3 && string(d[at-3:at]) == "end" {
				continue
			}
			s := i
			if s < len(d) && d[s] == '\r' {
				s++
			}
			if s < len(d) && d[s] == '\n' {
				s++
			}
			if s+3 > len(d) || d[s] != 0xFF || d[s+1] != 0xD8 || d[s+2] != 0xFF {
				continue
			}
			e := bytes.Index(d[s:], []byte("endstream"))
			if e < 0 {
				break
			}
			end := s + e
			for end > s && (d[end-1] == '\n' || d[end-1] == '\r') {
				end--
			}
			pp.jpgs = append(pp.jpgs, span{s, end})
			if len(pp.jpgs) >= 20000 {
				break
			}
		}
	}
	for _, sp := range pp.jpgs {
		n := sp.to - sp.from
		if length > 0 && (n < length-2 || n > length+2) {
			continue
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(pp.data[sp.from:sp.to]))
		if err != nil || cfg.Width != w || cfg.Height != h {
			continue
		}
		return pp.data[sp.from:sp.to]
	}
	return nil
}
