//go:build ignore

// Command gen writes the icons into assets/. Run it with `go generate
// ./internal/brand` from desktop/. The mark follows design.md 25: on a
// persimmon tile, a small square (the point where work starts), a thread that
// leaves it and turns down (the path an agent takes), and a cursor where the
// thread ends (the point a human picks it up). It is drawn on a unit square and
// supersampled, so it stays legible from 16 px to 256 px.
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"log"
	"os"
)

var (
	accent      = color.NRGBA{0xB6, 0x53, 0x3C, 0xFF}
	canvasLight = color.NRGBA{0xF5, 0xF3, 0xEE, 0xFF}
	canvasDark  = color.NRGBA{0x17, 0x17, 0x16, 0xFF}
)

// rect is an axis-aligned box on the unit square.
type rect struct{ x0, y0, x1, y1 float64 }

func (r rect) has(x, y float64) bool { return x >= r.x0 && x < r.x1 && y >= r.y0 && y < r.y1 }

// The tile and its figure, in unit coordinates. The thread is two bars of the
// same weight; the cursor sits below it with a gap, as a caret does under text.
var (
	tile   = rect{1.0 / 16, 1.0 / 16, 15.0 / 16, 15.0 / 16}
	radius = 0.2
	figure = []rect{
		{0.22, 0.22, 0.42, 0.42}, // the node
		{0.42, 0.28, 0.72, 0.36}, // the thread, across
		{0.64, 0.28, 0.72, 0.60}, // the thread, down
		{0.54, 0.67, 0.82, 0.76}, // the cursor
	}
)

func inTile(x, y float64) bool {
	if !tile.has(x, y) {
		return false
	}
	cx := min(max(x, tile.x0+radius), tile.x1-radius)
	cy := min(max(y, tile.y0+radius), tile.y1-radius)
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy <= radius*radius
}

func inFigure(x, y float64) bool {
	for _, r := range figure {
		if r.has(x, y) {
			return true
		}
	}
	return false
}

// ss is the supersampling factor per axis.
const ss = 8

// mark renders the tile at size px with the figure in the given colour. Each
// pixel averages ss*ss samples: coverage becomes alpha, and the figure's share
// of the covered samples blends its colour into the accent.
func mark(size int, inner color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := range size {
		for px := range size {
			var tileN, figN int
			for sy := range ss {
				for sx := range ss {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					if inTile(x, y) {
						tileN++
						if inFigure(x, y) {
							figN++
						}
					}
				}
			}
			if tileN == 0 {
				continue
			}
			f := float64(figN) / float64(tileN)
			mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-f) + float64(b)*f + 0.5) }
			img.SetNRGBA(px, py, color.NRGBA{
				R: mix(accent.R, inner.R),
				G: mix(accent.G, inner.G),
				B: mix(accent.B, inner.B),
				A: uint8(float64(tileN)/float64(ss*ss)*255 + 0.5),
			})
		}
	}
	return img
}

func encode(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// ico packs PNG images into one ICO; a 256 px image is stored as width 0.
func ico(sizes []int, inner color.NRGBA) []byte {
	var imgs [][]byte
	for _, s := range sizes {
		imgs = append(imgs, encode(mark(s, inner)))
	}
	var b bytes.Buffer
	hdr := []uint16{0, 1, uint16(len(sizes))}
	binary.Write(&b, binary.LittleEndian, hdr)
	off := 6 + 16*len(sizes)
	for i, s := range sizes {
		dim := byte(s)
		if s >= 256 {
			dim = 0
		}
		b.Write([]byte{dim, dim, 0, 0})
		binary.Write(&b, binary.LittleEndian, []uint16{1, 32})
		binary.Write(&b, binary.LittleEndian, uint32(len(imgs[i])))
		binary.Write(&b, binary.LittleEndian, uint32(off))
		off += len(imgs[i])
	}
	for _, im := range imgs {
		b.Write(im)
	}
	return b.Bytes()
}

func write(name string, data []byte) {
	if err := os.WriteFile("assets/"+name, data, 0o644); err != nil {
		log.Fatal(err)
	}
}

func main() {
	write("tray-light.png", encode(mark(32, canvasLight)))
	write("tray-dark.png", encode(mark(32, canvasDark)))
	write("tsukuru.ico", ico([]int{16, 20, 24, 32, 40, 48, 64, 256}, canvasLight))
}
