package brand

import (
	"bytes"
	"encoding/binary"
	"image/png"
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
