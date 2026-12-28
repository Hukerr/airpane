//go:build windows

package winapi

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
	"testing/iotest"
)

type slowPixels struct{ image.Image }

func TestClipboardImagePaths(t *testing.T) {
	for _, h := range []int{1, 2, 5} {
		r := image.Rect(10, 20, 27, 20+h)
		// Non-zero origin, non-contiguous rows and non-opaque colors.
		sub := image.NewNRGBA(r.Inset(-3)).SubImage(r).(*image.NRGBA)
		for i := range sub.Pix {
			sub.Pix[i] = byte(i * 31)
		}
		sub.Pix[3] = 255
		rgba := image.NewRGBA(r.Inset(-2)).SubImage(r).(*image.RGBA)
		for i := range rgba.Pix {
			rgba.Pix[i] = byte(i * 7)
		}
		for _, img := range []image.Image{sub, rgba} {
			ref := slowPixels{img}
			dib := EncodeImageToDIB(img)
			if !bytes.Equal(dib, EncodeImageToDIB(ref)) || hashImagePixels(img) != hashImagePixels(ref) {
				t.Fatal("fast pixel path changed the result")
			}
			for _, height := range []int{h, -h} {
				binary.LittleEndian.PutUint32(dib[8:12], uint32(height))
				snapshot := bytes.Clone(dib)
				plain, err := DecodeDIBToImage(dib)
				if err != nil || !bytes.Equal(snapshot, dib) {
					t.Fatal("read-only decode", err)
				}
				owned, err := decodeDIB(snapshot, true)
				if err != nil || !bytes.Equal(owned.Pix, plain.Pix) || &owned.Pix[0] != &snapshot[40] {
					t.Fatal("in-place decode", err)
				}
				if height > 0 && hashImagePixels(owned) != hashImagePixels(img) {
					t.Fatal("clipboard echo after round trip")
				}
			}
		}
	}
}

func TestClipboardPNGStream(t *testing.T) {
	var data bytes.Buffer
	for _, src := range []image.Image{
		image.NewRGBA(image.Rect(0, 0, 22, 17)),
		image.NewPaletted(image.Rect(0, 0, 8, 6), color.Palette{color.White, color.Black}),
		image.NewGray(image.Rect(0, 0, 8193, 1)),
	} {
		data.Reset()
		if err := png.Encode(&data, src); err != nil {
			t.Fatal(err)
		}
		img, err := decodeClipboardPNG(iotest.OneByteReader(bytes.NewReader(data.Bytes())))
		if src.Bounds().Dx() > 8192 {
			if err == nil {
				t.Fatal("oversized PNG accepted")
			}
		} else if err != nil || img.Bounds() != src.Bounds() || hashImagePixels(img) != hashImagePixels(src) {
			t.Fatalf("streamed %T changed: %v", src, err)
		}
		if _, err := decodeClipboardPNG(bytes.NewReader(data.Bytes()[:17])); err == nil {
			t.Fatal("accepted truncated PNG")
		}
	}
	var out boundedPNG
	if _, err := out.Write(make([]byte, MaxClipboardPNG+1)); err == nil || out.Len() != 0 {
		t.Fatal("PNG output exceeded limit")
	}
}

func BenchmarkClipboardImage4K(b *testing.B) {
	img := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = hashImagePixels(img)
		_ = EncodeImageToDIB(img)
	}
}
