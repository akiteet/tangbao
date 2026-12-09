//go:build windows

package cds

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func TestEncodeBMPDIB(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 255}) // top-left
	img.SetNRGBA(1, 0, color.NRGBA{R: 40, G: 50, B: 60, A: 255}) // top-right
	img.SetNRGBA(0, 1, color.NRGBA{R: 11, G: 22, B: 33, A: 200}) // bottom-left
	img.SetNRGBA(1, 1, color.NRGBA{R: 44, G: 55, B: 66, A: 128}) // bottom-right

	dib := encodeBMPDIB(img)
	if len(dib) != 40+2*2*4 {
		t.Fatalf("dib len = %d, want %d", len(dib), 40+16)
	}
	if binary.LittleEndian.Uint32(dib[0:4]) != 40 {
		t.Fatalf("biSize = %d, want 40", binary.LittleEndian.Uint32(dib[0:4]))
	}
	if binary.LittleEndian.Uint32(dib[4:8]) != 2 || binary.LittleEndian.Uint32(dib[8:12]) != 2 {
		t.Fatalf("unexpected dimensions %dx%d", binary.LittleEndian.Uint32(dib[4:8]), binary.LittleEndian.Uint32(dib[8:12]))
	}
	if binary.LittleEndian.Uint16(dib[14:16]) != 32 {
		t.Fatalf("biBitCount = %d, want 32", binary.LittleEndian.Uint16(dib[14:16]))
	}
	// Bottom-up DIB: first pixel comes from (0, 1) in BGRA order.
	r, g, b, a := img.At(0, 1).RGBA()
	if dib[40] != byte(b>>8) || dib[41] != byte(g>>8) || dib[42] != byte(r>>8) || dib[43] != byte(a>>8) {
		t.Fatalf("first bottom-up pixel BGRA = %v, want [%d %d %d %d]", dib[40:44], byte(b>>8), byte(g>>8), byte(r>>8), byte(a>>8))
	}
}
