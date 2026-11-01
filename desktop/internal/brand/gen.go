//go:build ignore

// Command gen writes the placeholder icons into assets/. Run it with
// `go generate ./internal/brand` from desktop/. The mark is a persimmon square
// with a small square inside it, in the design.md accent and canvas colours.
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

// mark draws the accent square (inset 1/16, corner radius 1/6) with an inner
// square of the given colour covering the middle quarter.
func mark(size int, inner color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	lo, hi := size/16, size-size/16
	r := size / 6
	in0, in1 := size*3/8, size*5/8
	for y := lo; y < hi; y++ {
		for x := lo; x < hi; x++ {
			if cornerOut(x, y, lo, hi, r) {
				continue
			}
			c := accent
			if x >= in0 && x < in1 && y >= in0 && y < in1 {
				c = inner
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func cornerOut(x, y, lo, hi, r int) bool {
	cx, cy := x, y
	switch {
	case x < lo+r:
		cx = lo + r
	case x >= hi-r:
		cx = hi - r - 1
	}
	switch {
	case y < lo+r:
		cy = lo + r
	case y >= hi-r:
		cy = hi - r - 1
	}
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy > r*r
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
	write("tsukuru.ico", ico([]int{16, 32, 48, 256}, canvasLight))
}
