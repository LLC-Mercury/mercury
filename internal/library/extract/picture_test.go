package extract

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"testing"
)

func pngOf(w, h int, c color.Color) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func TestPreparePictureSmallStaysAsIs(t *testing.T) {
	in := pngOf(100, 50, color.Black)
	p, err := PreparePicture(in)
	if err != nil || p.MIME != "image/png" || !bytes.Equal(p.Data, in) {
		t.Fatalf("small picture changed: %v %s", err, p.MIME)
	}
}

func TestPreparePictureDownscales(t *testing.T) {
	p, err := PreparePicture(pngOf(4096, 1024, color.RGBA{10, 20, 30, 255}))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(p.Data))
	if err != nil || cfg.Width != 2048 || cfg.Height != 512 {
		t.Fatalf("scaled to %dx%d: %v", cfg.Width, cfg.Height, err)
	}
	img, _ := png.Decode(bytes.NewReader(p.Data))
	if r, g, b, _ := img.At(100, 100).RGBA(); r>>8 != 10 || g>>8 != 20 || b>>8 != 30 {
		t.Fatalf("colour changed: %d %d %d", r>>8, g>>8, b>>8)
	}
}

func TestPreparePictureTransparencyOnWhite(t *testing.T) {
	p, err := PreparePicture(pngOf(3000, 100, color.NRGBA{0, 0, 0, 0}))
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(p.Data))
	if r, g, b, a := img.At(5, 5).RGBA(); r>>8 != 255 || g>>8 != 255 || b>>8 != 255 || a>>8 != 255 {
		t.Fatalf("transparent pixel became %d %d %d %d", r>>8, g>>8, b>>8, a>>8)
	}
}

func TestPreparePictureGIFFirstFrame(t *testing.T) {
	pal := color.Palette{color.White, color.Black}
	f1 := image.NewPaletted(image.Rect(0, 0, 40, 40), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, 40, 40), pal)
	for i := range f2.Pix {
		f2.Pix[i] = 1
	}
	var b bytes.Buffer
	gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{f1, f2}, Delay: []int{1, 1}})
	p, err := PreparePicture(b.Bytes())
	if err != nil || p.MIME != "image/png" {
		t.Fatalf("gif: %v %s", err, p.MIME)
	}
	img, _ := png.Decode(bytes.NewReader(p.Data))
	if r, _, _, _ := img.At(1, 1).RGBA(); r>>8 != 255 {
		t.Fatal("not the first frame")
	}
}

func TestPreparePictureRejects(t *testing.T) {
	if _, err := PreparePicture([]byte("not a picture")); err == nil {
		t.Fatal("garbage accepted")
	}
	webp := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 20)...)
	if p, err := PreparePicture(webp); err != nil || p.MIME != "image/webp" {
		t.Fatalf("webp: %v %s", err, p.MIME)
	}
}

func TestImageFilesNeedOCR(t *testing.T) {
	if Supported("a.png") || !SupportedWith("a.PNG", true) || SupportedWith("a.png", false) || !SupportedWith("a.pdf", false) {
		t.Fatal("picture support depends on recognition")
	}
	d, err := File("a.png", pngOf(50, 50, color.White))
	if err != nil || len(d.Pages) != 1 || d.Empty != 1 || d.Pictures == nil {
		t.Fatalf("image doc: %+v %v", d, err)
	}
	if _, err := File("a.jpg", []byte("junk")); err == nil {
		t.Fatal("damaged picture accepted")
	}
}
