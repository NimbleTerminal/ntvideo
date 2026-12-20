package ntvideo

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestPosterPNG(t *testing.T) {
	for _, img := range []image.Image{nil, image.NewRGBA(image.Rect(3, 3, 3, 9))} {
		if data, err := posterPNG(img); data != nil || err != nil {
			t.Fatalf("empty poster %v: %d bytes, %v", img, len(data), err)
		}
	}
	for _, c := range []struct {
		r    image.Rectangle
		w, h int
	}{
		{image.Rect(0, 0, 100, 50), 100, 50},
		{image.Rect(10, 20, 30, 60), 20, 40}, // a sub-image keeps its size
		{image.Rect(0, 0, 2048, 2048), 2048, 2048},
		{image.Rect(0, 0, 5000, 1000), 2048, 410},
		{image.Rect(0, 0, 1000, 3000), 683, 2048},
		{image.Rect(0, 0, 9000, 1), 2048, 1},
	} {
		src := image.NewRGBA(c.r)
		for y := c.r.Min.Y; y < c.r.Max.Y; y++ {
			for x := c.r.Min.X; x < c.r.Max.X; x++ {
				src.Set(x, y, color.RGBA{200, 0, 0, 255})
			}
		}
		data, err := posterPNG(src)
		if err != nil {
			t.Fatal(err)
		}
		got, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if b := got.Bounds(); b.Dx() != c.w || b.Dy() != c.h {
			t.Fatalf("%v gave %v, want %dx%d", c.r, b, c.w, c.h)
		}
		if r, g, b, a := got.At(got.Bounds().Min.X, got.Bounds().Min.Y).RGBA(); r>>8 != 200 || g != 0 || b != 0 || a>>8 != 255 {
			t.Fatalf("%v: color %d %d %d %d", c.r, r>>8, g>>8, b>>8, a>>8)
		}
	}
}
