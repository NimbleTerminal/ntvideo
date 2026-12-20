package ntvideo

import (
	"bytes"
	"image"
	"image/png"

	xdraw "golang.org/x/image/draw"
)

// maxPosterEdge bounds the longest edge of a browser poster. A larger poster
// is scaled down, aspect kept, before it is encoded: the native path never
// draws more than a 960x540 raster, and Cover's default output fits this box.
const maxPosterEdge = 2048

// posterPNG encodes a poster for the browser's <video poster>, scaled down to
// fit maxPosterEdge. It returns nil for a nil or empty image: no poster.
func posterPNG(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, nil
	}
	if longest := max(w, h); longest > maxPosterEdge {
		nw := max(1, (w*maxPosterEdge+longest/2)/longest)
		nh := max(1, (h*maxPosterEdge+longest/2)/longest)
		dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
