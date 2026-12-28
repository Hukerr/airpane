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
	b := img.Bounds()
	w := b.Dx()
	h := b.Dy()
	const headerSize = 40
	pixelBytes := w * h * 4
	out := make([]byte, headerSize+pixelBytes)

	binary.LittleEndian.PutUint32(out[0:4], headerSize)
	binary.LittleEndian.PutUint32(out[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(out[8:12], uint32(int32(h))) // positive = bottom-up
	binary.LittleEndian.PutUint16(out[12:14], 1)               // planes
	binary.LittleEndian.PutUint16(out[14:16], 32)              // 32bpp BGRA
	binary.LittleEndian.PutUint32(out[16:20], biRGB)           // uncompressed
	binary.LittleEndian.PutUint32(out[20:24], uint32(pixelBytes))

	off := headerSize
	for y := h - 1; y >= 0; y-- {
		sy := b.Min.Y + y
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, sy).RGBA()
			out[off+0] = uint8(bl >> 8)
			out[off+1] = uint8(g >> 8)
			out[off+2] = uint8(r >> 8)
			out[off+3] = uint8(a >> 8)
			off += 4
		}
	}
	return out
}

// DecodeDIBToImage parses a Windows CF_DIB buffer (24bpp or 32bpp, BI_RGB or BI_BITFIELDS,
// bottom-up or top-down, BITMAPINFOHEADER/V4/V5) into an *image.NRGBA.
func DecodeDIBToImage(dib []byte) (*image.NRGBA, error) {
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

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for row := 0; row < h; row++ {
		dstY := row
		if !topDown {
			dstY = h - 1 - row
		}
		rowStart := pixelOff + row*stride
		if bpp == 32 {
			if isDefaultBGRA {
				for x := 0; x < w; x++ {
					p := rowStart + x*4
					img.SetNRGBA(x, dstY, color.NRGBA{R: dib[p+2], G: dib[p+1], B: dib[p+0], A: 255})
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
	if nrgba, ok := img.(*image.NRGBA); ok {
		w, ht := b.Dx(), b.Dy()
		row := make([]byte, w*4)
		for y := 0; y < ht; y++ {
			srcRow := nrgba.Pix[y*nrgba.Stride : y*nrgba.Stride+w*4]
			for x := 0; x < w*4; x += 4 {
				row[x+0] = srcRow[x+0]
				row[x+1] = srcRow[x+1]
				row[x+2] = srcRow[x+2]
				row[x+3] = 255 // match DecodeDIBToImage alpha normalization so transparent PNGs never echo-loop
			}
			_, _ = h.Write(row)
		}
	} else {
		row := make([]byte, b.Dx()*4)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			off := 0
			for x := b.Min.X; x < b.Max.X; x++ {
				r, g, bl, _ := img.At(x, y).RGBA()
				row[off+0] = uint8(r >> 8)
				row[off+1] = uint8(g >> 8)
				row[off+2] = uint8(bl >> 8)
				row[off+3] = 255
				off += 4
			}
			_, _ = h.Write(row)
		}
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

// readClipboardImageDecoded copies CF_DIB on a locked OS thread and immediately releases the global
// Windows clipboard (< 0.5ms lock!) before running CPU decoding and PNG compression.
func readClipboardImageDecoded() ([]byte, [32]byte, bool) {
	avail, _, _ := procIsClipboardFormatAvailable.Call(cfDIB)
	if avail == 0 {
		return nil, [32]byte{}, false
	}
	dibCopy := copyClipboardDIBBytes()
	if len(dibCopy) == 0 {
		return nil, [32]byte{}, false
	}
	img, err := DecodeDIBToImage(dibCopy)
	if err != nil {
		return nil, [32]byte{}, false
	}
	pixelHash := hashImagePixels(img)
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed} // fast compression on LAN!
	if err := enc.Encode(&out, img); err != nil {
		return nil, [32]byte{}, false
	}
	return out.Bytes(), pixelHash, true
}

// ReadClipboardImagePNG reads a screenshot/image from the Windows clipboard and encodes it as PNG.
func ReadClipboardImagePNG() ([]byte, bool) {
	data, _, ok := readClipboardImageDecoded()
	return data, ok
}

// WriteClipboardImagePNG decodes a PNG byte slice and writes it as CF_DIB onto the Windows clipboard.
func WriteClipboardImagePNG(pngBytes []byte) error {
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return err
	}
	return writeDecodedImageToClipboard(img)
}

func writeDecodedImageToClipboard(img image.Image) error {
	dib := EncodeImageToDIB(img)

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(dib)))
	if hMem == 0 {
		return err
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return err
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(dib)), dib)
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

func (c *ClipboardSync) ApplyRemoteImage(pngBytes []byte) error {
	img, err := png.Decode(bytes.NewReader(pngBytes))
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
				if pngData, pixelHash, ok := readClipboardImageDecoded(); ok && len(pngData) > 0 && len(pngData) <= 16*1024*1024 && clipboardUnchanged(uint32(seq)) {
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
