//go:build windows

package winapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procOpenClipboard              = modUser32.NewProc("OpenClipboard")
	procCloseClipboard             = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard             = modUser32.NewProc("EmptyClipboard")
	procGetClipboardData           = modUser32.NewProc("GetClipboardData")
	procRegisterClipboardFormat    = modUser32.NewProc("RegisterClipboardFormatW")
	procSetClipboardData           = modUser32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = modUser32.NewProc("IsClipboardFormatAvailable")
	procGetClipboardSequenceNumber = modUser32.NewProc("GetClipboardSequenceNumber")

	procGlobalAlloc  = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree   = modKernel32.NewProc("GlobalFree")
	procGlobalLock   = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock = modKernel32.NewProc("GlobalUnlock")
	procGlobalSize   = modKernel32.NewProc("GlobalSize")
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	biRGB       = 0
	biBitfields = 3
)

// A manual copy is delivered over just the selected control channel. Other
// AirPane windows (and the local host service) must not rebroadcast it.
var sessionTextFormat = sync.OnceValue(func() uintptr {
	name, _ := windows.UTF16PtrFromString("AirPane.SessionText.v1")
	id, _, _ := procRegisterClipboardFormat.Call(uintptr(unsafe.Pointer(name)))
	return id
})

func openClipboardRetry(owner uintptr) bool {
	for i := 0; i < 8; i++ {
		if r, _, _ := procOpenClipboard.Call(owner); r != 0 {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return false
}

// ReadClipboardText reads UTF-16 Unicode text from the Windows clipboard.
func ReadClipboardText() (string, bool) {
	return readClipboardText(false)
}

func readClipboardText(forSync bool) (string, bool) {
	avail, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText)
	if avail == 0 {
		return "", false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardRetry(0) {
		return "", false
	}
	defer procCloseClipboard.Call()
	if forSync {
		if tagged, _, _ := procIsClipboardFormatAvailable.Call(sessionTextFormat()); tagged != 0 {
			return "", false
		}
	}

	hData, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hData == 0 {
		return "", false
	}
	sz, _, _ := procGlobalSize.Call(hData)
	maxChars := int(sz / 2)
	if maxChars <= 0 {
		return "", false
	}
	if maxChars > 1024*1024 {
		maxChars = 1024 * 1024
	}
	ptr, _, _ := procGlobalLock.Call(hData)
	if ptr == 0 {
		return "", false
	}
	defer procGlobalUnlock.Call(hData)

	u16 := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), maxChars)
	n := 0
	for n < maxChars && u16[n] != 0 {
		n++
	}
	return string(utf16.Decode(u16[:n])), true
}

// WriteClipboardText writes Unicode text into the Windows clipboard.
func WriteClipboardText(text string) error {
	return writeClipboardText(text, false)
}

func writeClipboardText(text string, sessionOnly bool) error {
	u16 := utf16.Encode([]rune(text))
	u16 = append(u16, 0)
	byteLen := uintptr(len(u16) * 2)

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return err
	}
	var tag uintptr
	defer func() {
		// Successful SetClipboardData transfers ownership to Windows.
		if hMem != 0 {
			procGlobalFree.Call(hMem)
		}
		if tag != 0 {
			procGlobalFree.Call(tag)
		}
	}()
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return err
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16)), u16)
	procGlobalUnlock.Call(hMem)
	if sessionOnly {
		if sessionTextFormat() == 0 {
			return errors.New("无法标记会话剪贴板")
		}
		const gmemZeroInit = 0x0040
		tag, _, err = procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, 1)
		if tag == 0 {
			return err
		}
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// EmptyClipboard requires a real owner for a subsequent SetClipboardData.
	// A message-only STATIC works in both the WebView and the headless host.
	class, _ := windows.UTF16PtrFromString("STATIC")
	const hwndMessage = ^uintptr(2)
	owner, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if owner == 0 {
		return err
	}
	defer procDestroyWindow.Call(owner)
	if !openClipboardRetry(owner) {
		return windows.ERROR_ACCESS_DENIED
	}
	defer procCloseClipboard.Call()
	if ok, _, err := procEmptyClipboard.Call(); ok == 0 {
		return err
	}
	if sessionOnly {
		if ok, _, err := procSetClipboardData.Call(sessionTextFormat(), tag); ok == 0 {
			return err
		}
		tag = 0
	}
	if ok, _, err := procSetClipboardData.Call(cfUnicodeText, hMem); ok == 0 {
		return err
	}
	hMem = 0
	return nil
}

// EncodeImageToDIB converts a Go image.Image into a standard Windows bottom-up 32bpp BGRA CF_DIB buffer.
func EncodeImageToDIB(img image.Image) []byte {
	out := make([]byte, dibSize(img))
	encodeDIB(out, img)
	return out
}

func dibSize(img image.Image) int {
	b := img.Bounds()
	return 40 + b.Dx()*b.Dy()*4
}

// The clipboard owns its HGLOBAL after SetClipboardData. Fill that buffer
// directly, without keeping a second full DIB on the Go heap.
func encodeDIB(out []byte, img image.Image) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	const headerSize = 40
	pixelBytes := w * h * 4
	clear(out[:headerSize])

	binary.LittleEndian.PutUint32(out[0:4], headerSize)
	binary.LittleEndian.PutUint32(out[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(out[8:12], uint32(int32(h))) // positive = bottom-up
	binary.LittleEndian.PutUint16(out[12:14], 1)               // planes
	binary.LittleEndian.PutUint16(out[14:16], 32)              // 32bpp BGRA
	binary.LittleEndian.PutUint32(out[16:20], biRGB)           // uncompressed
	binary.LittleEndian.PutUint32(out[20:24], uint32(pixelBytes))

	for y := 0; y < h; y++ {
		off := headerSize + (h-1-y)*w*4
		row := out[off : off+w*4]
		switch src := img.(type) {
		case *image.RGBA:
			encodeBGRARow(row, src.Pix[y*src.Stride:y*src.Stride+w*4], false)
		case *image.NRGBA:
			encodeBGRARow(row, src.Pix[y*src.Stride:y*src.Stride+w*4], true)
		default:
			for x := 0; x < w; x++ {
				r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				i := x * 4
				row[i], row[i+1], row[i+2], row[i+3] = byte(bl>>8), byte(g>>8), byte(r>>8), byte(a>>8)
			}
		}
	}
}

func encodeBGRARow(dst, src []byte, straightAlpha bool) {
	for i := 0; i+4 <= len(src); i += 4 {
		r, g, b, a := src[i], src[i+1], src[i+2], src[i+3]
		if straightAlpha && a != 255 {
			// Preserve the exact premultiplication and rounding of Image.At().RGBA().
			rr, gg, bb, _ := (color.NRGBA{R: r, G: g, B: b, A: a}).RGBA()
			r, g, b = byte(rr>>8), byte(gg>>8), byte(bb>>8)
		}
		dst[i], dst[i+1], dst[i+2], dst[i+3] = b, g, r, a
	}
}

// DecodeDIBToImage parses a Windows CF_DIB buffer (24bpp or 32bpp, BI_RGB or BI_BITFIELDS,
// bottom-up or top-down, BITMAPINFOHEADER/V4/V5) into an *image.NRGBA.
func DecodeDIBToImage(dib []byte) (*image.NRGBA, error) {
	return decodeDIB(dib, false)
}

// The clipboard watcher owns a private copy of the DIB. Reuse its pixel
// storage for a normal 32-bit screenshot after releasing the clipboard.
func decodeDIB(dib []byte, owned bool) (*image.NRGBA, error) {
	if len(dib) < 40 {
		return nil, errors.New("dib too short")
	}
	headerSize := int(binary.LittleEndian.Uint32(dib[0:4]))
	if headerSize < 40 || headerSize > len(dib) {
		return nil, errors.New("invalid dib header size")
	}
	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	rawH := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	comp := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := int(binary.LittleEndian.Uint32(dib[32:36]))

	topDown := rawH < 0
	h := rawH
	if h < 0 {
		h = -h
	}
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return nil, errors.New("unsupported dib dimensions")
	}
	if bpp != 24 && bpp != 32 {
		return nil, errors.New("unsupported dib bit depth")
	}
	if comp != biRGB && comp != biBitfields {
		return nil, errors.New("unsupported dib compression")
	}

	pixelOff := headerSize
	rMask := uint32(0x00FF0000)
	gMask := uint32(0x0000FF00)
	bMask := uint32(0x000000FF)
	if comp == biBitfields {
		maskOff := 40
		if headerSize == 40 {
			pixelOff += 12 // 3 DWORD bitmasks follow BITMAPINFOHEADER
		}
		if maskOff+12 <= len(dib) {
			rm := binary.LittleEndian.Uint32(dib[maskOff : maskOff+4])
			gm := binary.LittleEndian.Uint32(dib[maskOff+4 : maskOff+8])
			bm := binary.LittleEndian.Uint32(dib[maskOff+8 : maskOff+12])
			if rm != 0 && gm != 0 && bm != 0 {
				rMask, gMask, bMask = rm, gm, bm
			}
		}
	}
	if clrUsed > 0 {
		pixelOff += clrUsed * 4
	}
	if pixelOff >= len(dib) {
		return nil, errors.New("dib missing pixel data")
	}

	stride := ((w*bpp + 31) / 32) * 4
	if pixelOff+stride*h > len(dib) {
		return nil, errors.New("dib truncated pixel buffer")
	}

	maskShift := func(m uint32) uint {
		if m == 0 {
			return 0
		}
		var s uint
		for (m & 1) == 0 {
			m >>= 1
			s++
		}
		return s
	}
	rShift, gShift, bShift := maskShift(rMask), maskShift(gMask), maskShift(bMask)
	isDefaultBGRA := rMask == 0x00FF0000 && gMask == 0x0000FF00 && bMask == 0x000000FF

	if owned && bpp == 32 && isDefaultBGRA {
		pix := dib[pixelOff : pixelOff+stride*h : pixelOff+stride*h]
		if !topDown {
			// Swap complete rows before converting BGRA to RGBA. A single
			// scanline is enough even for odd heights or a one-row DIB.
			tmp := make([]byte, stride)
			for y := 0; y < h/2; y++ {
				lo, hi := pix[y*stride:(y+1)*stride], pix[(h-y-1)*stride:(h-y)*stride]
				copy(tmp, lo)
				copy(lo, hi)
				copy(hi, tmp)
			}
		}
		for i := 0; i < len(pix); i += 4 {
			pix[i], pix[i+2], pix[i+3] = pix[i+2], pix[i], 255
		}
		return &image.NRGBA{Pix: pix, Stride: stride, Rect: image.Rect(0, 0, w, h)}, nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for row := 0; row < h; row++ {
		dstY := row
		if !topDown {
			dstY = h - 1 - row
		}
		rowStart := pixelOff + row*stride
		if bpp == 32 {
			if isDefaultBGRA {
				dst := img.Pix[dstY*img.Stride : dstY*img.Stride+w*4]
				src := dib[rowStart : rowStart+w*4]
				for i := 0; i < len(src); i += 4 {
					dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], 255
				}
			} else {
				for x := 0; x < w; x++ {
					p := rowStart + x*4
					px := binary.LittleEndian.Uint32(dib[p : p+4])
					img.SetNRGBA(x, dstY, color.NRGBA{
						R: uint8((px & rMask) >> rShift),
						G: uint8((px & gMask) >> gShift),
						B: uint8((px & bMask) >> bShift),
						A: 255,
					})
				}
			}
		} else {
			for x := 0; x < w; x++ {
				p := rowStart + x*3
				img.SetNRGBA(x, dstY, color.NRGBA{R: dib[p+2], G: dib[p+1], B: dib[p+0], A: 255})
			}
		}
	}
	return img, nil
}

func hashImagePixels(img image.Image) [32]byte {
	h := sha256.New()
	b := img.Bounds()
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(b.Dx()))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(b.Dy()))
	_, _ = h.Write(hdr[:])
	var pix []byte
	var stride int
	straightAlpha := false
	switch src := img.(type) {
	case *image.NRGBA:
		pix, stride = src.Pix, src.Stride
		straightAlpha = true
	case *image.RGBA:
		pix, stride = src.Pix, src.Stride
	}
	// Hash raw rows for opaque screenshots. A single scratch row handles
	// transparency, non-zero bounds, padded strides and uncommon image types.
	width := b.Dx() * 4
	var scratch []byte
	for y := 0; y < b.Dy(); y++ {
		var row []byte
		if pix != nil {
			row = pix[y*stride : y*stride+width]
			for i := 3; i < width; i += 4 {
				if row[i] == 255 {
					continue
				}
				if scratch == nil {
					scratch = make([]byte, width)
				}
				copy(scratch, row)
				for j := i; j < width; j += 4 {
					if straightAlpha && row[j] != 255 {
						r, g, bl, _ := (color.NRGBA{R: row[j-3], G: row[j-2], B: row[j-1], A: row[j]}).RGBA()
						scratch[j-3], scratch[j-2], scratch[j-1] = byte(r>>8), byte(g>>8), byte(bl>>8)
					}
					scratch[j] = 255
				}
				row = scratch
				break
			}
		} else {
			if scratch == nil {
				scratch = make([]byte, width)
			}
			for x := 0; x < b.Dx(); x++ {
				r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				i := x * 4
				scratch[i], scratch[i+1], scratch[i+2], scratch[i+3] = byte(r>>8), byte(g>>8), byte(bl>>8), 255
			}
			row = scratch
		}
		_, _ = h.Write(row)
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func copyClipboardDIBBytes() []byte {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardRetry(0) {
		return nil
	}
	defer procCloseClipboard.Call()

	hData, _, _ := procGetClipboardData.Call(cfDIB)
	if hData == 0 {
		return nil
	}
	sz, _, _ := procGlobalSize.Call(hData)
	// Cap at 64MB raw DIB (~4K RGBA is ~33MB)
	if sz < 40 || sz > 64*1024*1024 {
		return nil
	}
	ptr, _, _ := procGlobalLock.Call(hData)
	if ptr == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(hData)

	dibCopy := make([]byte, sz)
	copy(dibCopy, unsafe.Slice((*byte)(unsafe.Pointer(ptr)), sz))
	return dibCopy
}

// Limit the output while encoding. Large incompressible screenshots
// can exceed the transport budget well before the last scanline.
const MaxClipboardPNG = 16 << 20

type boundedPNG struct{ bytes.Buffer }

func (b *boundedPNG) Write(data []byte) (int, error) {
	if len(data) > MaxClipboardPNG-b.Len() {
		return 0, errors.New("剪贴板图片过大")
	}
	return b.Buffer.Write(data)
}

// Release the global clipboard before decoding and compressing the copy.
func readClipboardImageDecoded(previous [32]byte) ([]byte, [32]byte, bool) {
	avail, _, _ := procIsClipboardFormatAvailable.Call(cfDIB)
	if avail == 0 {
		return nil, [32]byte{}, false
	}
	dibCopy := copyClipboardDIBBytes()
	if len(dibCopy) == 0 {
		return nil, [32]byte{}, false
	}
	img, err := decodeDIB(dibCopy, true)
	if err != nil {
		return nil, [32]byte{}, false
	}
	pixelHash := hashImagePixels(img)
	if pixelHash == previous {
		return nil, pixelHash, false
	}
	var out boundedPNG
	enc := png.Encoder{CompressionLevel: png.BestSpeed} // fast compression on LAN!
	if err := enc.Encode(&out, img); err != nil {
		return nil, [32]byte{}, false
	}
	return out.Bytes(), pixelHash, true
}

// ReadClipboardImagePNG reads a screenshot/image from the Windows clipboard and encodes it as PNG.
func ReadClipboardImagePNG() ([]byte, bool) {
	data, _, ok := readClipboardImageDecoded([32]byte{})
	return data, ok
}

// Check dimensions before allocating pixel storage. Replay only the PNG
// header to the decoder, leaving compressed image data in the source stream.
func decodeClipboardPNG(src io.Reader) (image.Image, error) {
	var prefix bytes.Buffer
	cfg, err := png.DecodeConfig(io.TeeReader(io.LimitReader(src, 1<<20), &prefix))
	if err != nil {
		return nil, err
	}
	bytesPerPixel := 4
	if cfg.ColorModel == color.RGBA64Model || cfg.ColorModel == color.NRGBA64Model {
		bytesPerPixel = 8
	}
	if cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > (64<<20)/bytesPerPixel {
		return nil, errors.New("剪贴板图片尺寸超出限制")
	}
	return png.Decode(io.MultiReader(&prefix, src))
}

// WriteClipboardImagePNG decodes a PNG byte slice and writes it as CF_DIB onto the Windows clipboard.
func WriteClipboardImagePNG(pngBytes []byte) error {
	img, err := decodeClipboardPNG(bytes.NewReader(pngBytes))
	if err != nil {
		return err
	}
	return writeDecodedImageToClipboard(img)
}

func writeDecodedImageToClipboard(img image.Image) error {
	size := dibSize(img)
	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(size))
	if hMem == 0 {
		return err
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return err
	}
	encodeDIB(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), size), img)
	procGlobalUnlock.Call(hMem)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardRetry(0) {
		procGlobalFree.Call(hMem)
		return windows.ERROR_ACCESS_DENIED
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	r, _, err := procSetClipboardData.Call(cfDIB, hMem)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return err
	}
	return nil
}

// ClipboardSync watches the local Windows clipboard for BOTH text and screenshot images,
// suppressing echoes when ApplyRemoteText / ApplyRemoteImage is called.
type ClipboardSync struct {
	writeMu      sync.Mutex
	imageMu      sync.Mutex // at most one full-resolution decode per window, independent of text input
	applying     atomic.Bool
	mu           sync.Mutex
	lastTextHash [32]byte
	lastImgHash  [32]byte
	lastSeq      uint32
}

func NewClipboardSync() *ClipboardSync {
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	cs := &ClipboardSync{lastSeq: uint32(seq)}
	if txt, ok := ReadClipboardText(); ok {
		cs.lastTextHash = sha256.Sum256([]byte(txt))
	}
	return cs
}

func (c *ClipboardSync) ApplyRemote(text string) error {
	return c.applyText(text, false)
}

// CopyForSession always writes, even if another application replaced the
// clipboard since our last poll and the last copied text was identical.
func (c *ClipboardSync) CopyForSession(text string) error {
	return c.applyText(text, true)
}

func (c *ClipboardSync) applyText(text string, sessionOnly bool) error {
	h := sha256.Sum256([]byte(text))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if !sessionOnly {
		seq, _, _ := procGetClipboardSequenceNumber.Call()
		c.mu.Lock()
		same := h == c.lastTextHash && uint32(seq) == c.lastSeq
		c.mu.Unlock()
		if same {
			return nil
		}
	}

	c.applying.Store(true)
	defer c.applying.Store(false)

	if err := writeClipboardText(text, sessionOnly); err != nil {
		return err
	}
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	c.mu.Lock()
	c.lastTextHash = h
	c.lastImgHash = [32]byte{}
	c.lastSeq = uint32(seq)
	c.mu.Unlock()
	return nil
}

func (c *ClipboardSync) ApplyRemoteImage(src io.Reader) error {
	c.imageMu.Lock()
	defer c.imageMu.Unlock()
	img, err := decodeClipboardPNG(src)
	if err != nil {
		return err
	}
	// Hash canonical decoded pixels (not PNG container bytes) so re-encoding never causes echo loops!
	h := hashImagePixels(img)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	c.mu.Lock()
	if h == c.lastImgHash {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	c.applying.Store(true)
	defer c.applying.Store(false)

	if err := writeDecodedImageToClipboard(img); err != nil {
		return err
	}
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	c.mu.Lock()
	c.lastImgHash = h
	c.lastTextHash = [32]byte{}
	c.lastSeq = uint32(seq)
	c.mu.Unlock()
	return nil
}

// Recheck after reading the text or encoding a screenshot. A voice IME
// may have replaced the clipboard since the poll began.
func clipboardUnchanged(seq uint32) bool {
	current, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(current) == seq
}

// Watch polls clipboard sequence changes (single cheap Win32 integer check when idle).
// If shouldSync is provided and returns false (e.g. 0 remote clients connected), it updates
// lastSeq without opening the clipboard or allocating/encoding screenshots.
func (c *ClipboardSync) Watch(ctx context.Context, shouldSync func() bool, onText func(string), onImage func(pngBytes []byte)) {
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if c.applying.Load() {
				continue
			}
			seq, _, _ := procGetClipboardSequenceNumber.Call()
			c.mu.Lock()
			changed := uint32(seq) != c.lastSeq
			c.lastSeq = uint32(seq)
			c.mu.Unlock()
			if !changed {
				continue
			}
			if (shouldSync != nil && !shouldSync()) || privateClipboard(draftScope, uint32(seq)) {
				continue
			}

			// Check text first (fast path)
			if onText != nil {
				if txt, ok := readClipboardText(true); ok && txt != "" && len(txt) <= 512*1024 && clipboardUnchanged(uint32(seq)) {
					h := sha256.Sum256([]byte(txt))
					c.mu.Lock()
					dup := h == c.lastTextHash
					if !dup {
						c.lastTextHash = h
						c.lastImgHash = [32]byte{}
					}
					c.mu.Unlock()
					if !dup {
						onText(txt)
						continue
					}
				}
			}

			// Check image screenshot (CF_DIB)
			if onImage != nil {
				c.mu.Lock()
				previous := c.lastImgHash
				c.mu.Unlock()
				if pngData, pixelHash, ok := readClipboardImageDecoded(previous); ok && len(pngData) > 0 && len(pngData) <= MaxClipboardPNG && clipboardUnchanged(uint32(seq)) {
					c.mu.Lock()
					dup := pixelHash == c.lastImgHash
					if !dup {
						c.lastImgHash = pixelHash
						c.lastTextHash = [32]byte{}
					}
					c.mu.Unlock()
					if !dup {
						onImage(pngData)
					}
				}
			}
		}
	}
}
