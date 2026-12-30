package notice

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
)

// tileMax is the widest picture that is tiled, in pixels: an icon beside a
// name is far smaller.
const tileMax = 512

// tiled is the pictures with each one that has a dark partner laid on a
// small tile in the color a thing's name sits on. A client that darkens a
// letter by itself, and drops the styles that would swap the picture, keeps
// the light one: the tile is what it can still be seen on. In a light letter
// the tile cannot be told from what is behind it.
func (b *Brief) tiled() []Picture {
	light := map[string]bool{}
	mark := func(line []Span) {
		for _, s := range line {
			if s.Picture != "" && s.Dark != "" {
				light[s.Picture] = true
			}
		}
	}
	mark(b.Over)
	for _, k := range b.Blocks {
		for _, r := range k.Rows {
			mark(r.Line)
		}
	}
	out := make([]Picture, len(b.Pictures))
	for i, p := range b.Pictures {
		out[i] = p
		if light[p.ID] {
			out[i] = p.tiled()
		}
	}
	return out
}

// tiled is the picture on its tile, or as it came when it cannot be read.
func (p Picture) tiled() Picture {
	size, _, err := image.DecodeConfig(bytes.NewReader(p.Data))
	if err != nil || size.Width > tileMax || size.Height > tileMax {
		return p
	}
	src, _, err := image.Decode(bytes.NewReader(p.Data))
	if err != nil {
		return p
	}
	at := src.Bounds()
	w, h := at.Dx(), at.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := float64(min(w, h)) / 5
	for y := range h {
		for x := range w {
			// How far the pixel's middle is past the corner's round edge.
			px, py := float64(x)+.5, float64(y)+.5
			dx := max(r-px, px-(float64(w)-r), 0)
			dy := max(r-py, py-(float64(h)-r), 0)
			in := min(max(r-math.Hypot(dx, dy)+.5, 0), 1)
			dst.SetNRGBA(x, y, color.NRGBA{R: thingGround.R, G: thingGround.G, B: thingGround.B, A: uint8(in * 255)})
		}
	}
	draw.Draw(dst, dst.Bounds(), src, at.Min, draw.Over)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return p
	}
	return Picture{ID: p.ID, Type: "image/png", Data: buf.Bytes()}
}
