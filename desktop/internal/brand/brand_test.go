package brand

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"slices"
	"testing"
)

// DT-1.S3: each embedded asset is non-empty with a valid image header.
func TestTrayIconsArePNG(t *testing.T) {
	for name, b := range map[string][]byte{"light": TrayLight(), "dark": TrayDark()} {
		if len(b) == 0 {
			t.Fatalf("%s: empty", name)
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("%s: not a PNG: %v", name, err)
		}
		if r := img.Bounds(); r.Dx() == 0 || r.Dx() != r.Dy() {
			t.Errorf("%s: bounds %v, want a non-empty square", name, r)
		}
	}
	if bytes.Equal(TrayLight(), TrayDark()) {
		t.Error("light and dark variants must differ")
	}
}

// The mark is drawn supersampled: its rounded corners fade through partial alpha
// instead of stepping, and the tile's corner pixels stay fully transparent.
func TestTrayIconsAreAntialiased(t *testing.T) {
	for name, b := range map[string][]byte{"light": TrayLight(), "dark": TrayDark()} {
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		r := img.Bounds()
		if _, _, _, a := img.At(r.Min.X, r.Min.Y).RGBA(); a != 0 {
			t.Errorf("%s: corner pixel alpha %d, want transparent", name, a)
		}
		partial := 0
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if _, _, _, a := img.At(x, y).RGBA(); a > 0 && a < 0xffff {
					partial++
				}
			}
		}
		if partial == 0 {
			t.Errorf("%s: no partially covered pixel, the edges are stepped", name)
		}
	}
}

// Windows picks the exe icon per DPI and view: every size it asks for is present.
func TestExeIconCarriesEveryShellSize(t *testing.T) {
	b := ExeIcon()
	count := int(binary.LittleEndian.Uint16(b[4:]))
	var got []int
	for i := range count {
		w := int(b[6+16*i])
		if w == 0 {
			w = 256
		}
		got = append(got, w)
	}
	want := []int{16, 20, 24, 32, 40, 48, 64, 256}
	if !slices.Equal(got, want) {
		t.Errorf("ico sizes = %v, want %v", got, want)
	}
}

func TestExeIconIsICO(t *testing.T) {
	b := ExeIcon()
	if len(b) < 22 {
		t.Fatalf("ico is %d bytes", len(b))
	}
	reserved, kind, count := binary.LittleEndian.Uint16(b[0:]), binary.LittleEndian.Uint16(b[2:]), binary.LittleEndian.Uint16(b[4:])
	if reserved != 0 || kind != 1 || count == 0 {
		t.Fatalf("ICONDIR = %d %d %d, want 0 1 >0", reserved, kind, count)
	}
	// Every entry's image must lie inside the file.
	for i := 0; i < int(count); i++ {
		e := b[6+16*i:]
		size, off := binary.LittleEndian.Uint32(e[8:]), binary.LittleEndian.Uint32(e[12:])
		if size == 0 || int(off)+int(size) > len(b) {
			t.Errorf("entry %d: size %d offset %d outside %d bytes", i, size, off, len(b))
		}
	}
}
