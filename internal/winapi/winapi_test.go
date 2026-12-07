//go:build windows

package winapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

func TestStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(winMouseInput{}); got != 40 {
		t.Fatalf("winMouseInput size = %d, want 40", got)
	}
	if got := unsafe.Sizeof(winKeybdInput{}); got != 40 {
		t.Fatalf("winKeybdInput size = %d, want 40", got)
	}
	if got := unsafe.Sizeof(devModeW{}); got != 220 {
		t.Fatalf("devModeW size = %d, want 220", got)
	}
	if got := unsafe.Sizeof(monitorInfoExW{}); got != 104 {
		t.Fatalf("monitorInfoExW size = %d, want 104", got)
	}
	if got := unsafe.Sizeof(dxgiAdapterDesc1{}); got != 312 {
		t.Fatalf("dxgiAdapterDesc1 size = %d, want 312", got)
	}
	if got := unsafe.Sizeof(dxgiOutputDesc{}); got != 96 {
		t.Fatalf("dxgiOutputDesc size = %d, want 96", got)
	}
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 976 {
		t.Fatalf("notifyIconDataW size = %d, want 976", got)
	}
	if got := unsafe.Sizeof(cursorInfo{}); got != 24 {
		t.Fatalf("cursorInfo size = %d, want 24", got)
	}
	if got := unsafe.Sizeof(openFileNameW{}); got != 152 {
		t.Fatalf("openFileNameW size = %d, want 152", got)
	}
	if got := unsafe.Sizeof(shellExecuteInfoW{}); got != 112 {
		t.Fatalf("shellExecuteInfoW size = %d, want 112", got)
	}
}

func TestEnumDisplays(t *testing.T) {
	EnablePerMonitorDPI()
	displays, err := EnumDisplays()
	if err != nil {
		t.Fatalf("EnumDisplays failed: %v", err)
	}
	if len(displays) == 0 {
		t.Fatalf("expected at least 1 display")
	}
	for _, d := range displays {
		t.Logf("Display %d: %s | %s | pos=(%d,%d) %dx%d@%dHz | DXGI adapter=%d output=%d (%s)",
			d.ID, d.Name, d.Label, d.X, d.Y, d.Width, d.Height, d.RefreshRate, d.AdapterIdx, d.OutputIdx, d.AdapterName)
		if d.Width <= 0 || d.Height <= 0 {
			t.Errorf("invalid display size: %+v", d)
		}
	}
}

func TestWASAPILoopbackSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	var buf bytes.Buffer
	var sr, ch int
	err := CaptureWASAPILoopback(ctx, func(sampleRate, channels int) {
		sr, ch = sampleRate, channels
	}, &buf)
	if err != nil {
		t.Fatalf("CaptureWASAPILoopback failed: %v", err)
	}
	t.Logf("WASAPI captured %d bytes at %dHz %dch", buf.Len(), sr, ch)
	if buf.Len() == 0 {
		t.Fatalf("expected non-zero PCM output")
	}
}

func TestClipboardDIBImageRoundtrip(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 16, 12))
	src.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 255})     // top-left: Red
	src.SetNRGBA(15, 0, color.NRGBA{R: 0, G: 255, B: 0, A: 255})    // top-right: Green
	src.SetNRGBA(0, 11, color.NRGBA{R: 0, G: 0, B: 255, A: 255})    // bottom-left: Blue
	src.SetNRGBA(15, 11, color.NRGBA{R: 255, G: 255, B: 0, A: 255}) // bottom-right: Yellow

	dib := EncodeImageToDIB(src)
	dst, err := DecodeDIBToImage(dib)
	if err != nil {
		t.Fatalf("DecodeDIBToImage failed: %v", err)
	}
	if dst.Bounds() != src.Bounds() {
		t.Fatalf("bounds mismatch: got %v want %v", dst.Bounds(), src.Bounds())
	}
	for _, pt := range [][2]int{{0, 0}, {15, 0}, {0, 11}, {15, 11}} {
		got := dst.NRGBAAt(pt[0], pt[1])
		want := src.NRGBAAt(pt[0], pt[1])
		if got != want {
			t.Fatalf("pixel (%d,%d) mismatch: got %+v want %+v", pt[0], pt[1], got, want)
		}
	}
}

func TestCurrentWorkingSetMB(t *testing.T) {
	mb := CurrentWorkingSetMB()
	t.Logf("Current test process working set: %.2f MB", mb)
	if mb <= 0 {
		t.Fatalf("expected positive working set MB, got %f", mb)
	}
}

func TestResidentGuards(t *testing.T) {
	if got := unsafe.Sizeof(jobObjectExtendedLimitInfoStruct{}); got != 144 {
		t.Fatalf("jobObjectExtendedLimitInfoStruct size = %d, want 144", got)
	}

	job := NewKillOnCloseJob()
	if job == nil {
		t.Fatal("NewKillOnCloseJob returned nil")
	}
	job.Close()

	const testMutex = "Local\\AirPaneUnitTestMutex2026"
	g1, ok1, err := AcquireSingleInstance(testMutex)
	if err != nil || !ok1 {
		t.Fatalf("first AcquireSingleInstance failed: ok=%v err=%v", ok1, err)
	}
	g2, ok2, err := AcquireSingleInstance(testMutex)
	if err != nil || ok2 || g2 != nil {
		t.Fatalf("second AcquireSingleInstance should fail while first is held: ok=%v err=%v", ok2, err)
	}
	g1.Release()

	g3, ok3, err := AcquireSingleInstance(testMutex)
	if err != nil || !ok3 {
		t.Fatalf("AcquireSingleInstance after Release failed: ok=%v err=%v", ok3, err)
	}
	g3.Release()

	// Verify native UTF-16LE Task Scheduler XML builder escapes special chars & Chinese paths cleanly
	xmlBytes := buildScheduledTaskXML(`C:\Test\中文&路径\AirPane.exe`, `C:\Test\中文&路径`, `PC\User`)
	if len(xmlBytes) < 4 || xmlBytes[0] != 0xFF || xmlBytes[1] != 0xFE {
		t.Fatalf("Task Scheduler XML missing UTF-16LE BOM")
	}
	u16 := make([]uint16, (len(xmlBytes)-2)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(xmlBytes[2+i*2 : 4+i*2])
	}
	decodedXML := string(utf16.Decode(u16))
	if !strings.Contains(decodedXML, `C:\Test\中文&amp;路径\AirPane.exe`) || !strings.Contains(decodedXML, `<RunLevel>HighestAvailable</RunLevel>`) {
		t.Fatalf("unexpected Task Scheduler XML: %s", decodedXML)
	}

	// Verify firewall port list parser rejects invalid ports & deduplicates valid ones
	ports, err := parsePortList("9477, 9477, 9480")
	if err != nil || len(ports) != 2 || ports[0] != 9477 || ports[1] != 9480 {
		t.Fatalf("parsePortList valid failed: ports=%v err=%v", ports, err)
	}
	if _, err := parsePortList("9477;calc.exe"); err == nil {
		t.Fatal("parsePortList must reject command injection payload")
	}

	// Verify pure-COM IShellLinkW + IPersistFile creates a valid Windows .lnk file without PowerShell
	lnkPath := filepath.Join(t.TempDir(), "AirPane_Test_中文.lnk")
	curExe, _ := os.Executable()
	if err := createWindowsShortcut(lnkPath, curExe, filepath.Dir(curExe), "AirPane 测试快捷方式"); err != nil {
		t.Fatalf("createWindowsShortcut failed: %v", err)
	}
	lnkData, err := os.ReadFile(lnkPath)
	if err != nil || len(lnkData) < 20 {
		t.Fatalf("shortcut .lnk not readable: err=%v len=%d", err, len(lnkData))
	}
	// Official Shell Link Binary File Format magic: HeaderSize = 0x0000004C + CLSID_ShellLink
	if binary.LittleEndian.Uint32(lnkData[0:4]) != 0x0000004C || binary.LittleEndian.Uint32(lnkData[4:8]) != 0x00021401 {
		t.Fatalf("invalid .lnk binary header: %x", lnkData[:12])
	}

	// Verify dedicated locked-thread anti-sleep toggle does not panic/block
	SetPreventSystemSleep(true)
	SetPreventSystemSleep(false)
}

func TestNoCallbackLeak(t *testing.T) {
	EnablePerMonitorDPI()
	pid := os.Getpid()
	for i := 0; i < 60; i++ {
		ds, err := EnumDisplays()
		if err != nil || len(ds) == 0 {
			t.Fatalf("EnumDisplays iter %d failed: %v", i, err)
		}
		_ = FocusWindowByPID(pid)
	}
}

func TestPixelExactVirtualScreenMapping(t *testing.T) {
	EnablePerMonitorDPI()
	displays, err := EnumDisplays()
	if err != nil || len(displays) == 0 {
		t.Fatalf("EnumDisplays failed: %v", err)
	}
	vx := getSystemMetrics(smXVirtualScreen)
	vy := getSystemMetrics(smYVirtualScreen)
	vw := getSystemMetrics(smCXVirtualScreen)
	vh := getSystemMetrics(smCYVirtualScreen)
	t.Logf("Virtual screen: origin=(%d,%d) size=%dx%d", vx, vy, vw, vh)

	for _, d := range displays {
		for _, frac := range []float64{0, 0.001, 0.25, 0.5, 0.75, 0.999, 1.0} {
			absX, absY := mapDisplayNormToVirtual(d, frac, frac)
			wantX := int(math.Round(float64(d.X) + frac*float64(d.Width-1)))
			wantY := int(math.Round(float64(d.Y) + frac*float64(d.Height-1)))
			// Windows win32k inverse formula: vx + floor(Dx * vw / 65536)
			gotX := vx + int((int64(absX)*int64(vw))>>16)
			gotY := vy + int((int64(absY)*int64(vh))>>16)
			if gotX != wantX || gotY != wantY {
				t.Fatalf("display #%d (%dx%d at %d,%d) frac=%.3f: got (%d,%d) want (%d,%d) [abs=%d,%d]",
					d.ID, d.Width, d.Height, d.X, d.Y, frac, gotX, gotY, wantX, wantY, absX, absY)
			}
		}
	}
}

func TestClipboardDIBBitfieldsAndPixelHash(t *testing.T) {
	// Build a 2x1 32bpp BI_BITFIELDS DIB with RGBA masks (R=0xFF, G=0xFF00, B=0xFF0000)
	dib := make([]byte, 40+12+8)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], 2)
	binary.LittleEndian.PutUint32(dib[8:12], 1)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 32)
	binary.LittleEndian.PutUint32(dib[16:20], biBitfields)
	binary.LittleEndian.PutUint32(dib[40:44], 0x000000FF) // R
	binary.LittleEndian.PutUint32(dib[44:48], 0x0000FF00) // G
	binary.LittleEndian.PutUint32(dib[48:52], 0x00FF0000) // B
	// Pixel 0: R=12, G=34, B=56
	binary.LittleEndian.PutUint32(dib[52:56], 0x0038220C)
	// Pixel 1: R=200, G=100, B=50
	binary.LittleEndian.PutUint32(dib[56:60], 0x003264C8)

	img, err := DecodeDIBToImage(dib)
	if err != nil {
		t.Fatalf("DecodeDIBToImage BI_BITFIELDS failed: %v", err)
	}
	if p0 := img.NRGBAAt(0, 0); p0 != (color.NRGBA{R: 12, G: 34, B: 56, A: 255}) {
		t.Fatalf("pixel 0 mismatch: got %+v", p0)
	}
	if p1 := img.NRGBAAt(1, 0); p1 != (color.NRGBA{R: 200, G: 100, B: 50, A: 255}) {
		t.Fatalf("pixel 1 mismatch: got %+v", p1)
	}

	// Verify canonical pixel hash is identical across different PNG compression levels (zero echo!)
	var bFast, bBest bytes.Buffer
	_ = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&bFast, img)
	_ = (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&bBest, img)
	dec1, _ := png.Decode(&bFast)
	dec2, _ := png.Decode(&bBest)
	if hashImagePixels(dec1) != hashImagePixels(dec2) {
		t.Fatal("canonical pixel hash differed across PNG re-encodes")
	}
}

func TestWASAPIPCMConversions(t *testing.T) {
	// 1. Float32 +0.5 and -0.5
	f32 := make([]byte, 8)
	binary.LittleEndian.PutUint32(f32[0:4], math.Float32bits(0.5))
	binary.LittleEndian.PutUint32(f32[4:8], math.Float32bits(-0.5))
	dst := make([]byte, 4)
	convertToS16LE(f32, dst, 1, 2, 2, 32, true)
	l := int16(binary.LittleEndian.Uint16(dst[0:2]))
	r := int16(binary.LittleEndian.Uint16(dst[2:4]))
	if l < 16300 || l > 16400 || r > -16300 || r < -16400 {
		t.Fatalf("float32 conversion unexpected: L=%d R=%d", l, r)
	}

	// 2. Int32 PCM (high-res DAC)
	i32 := make([]byte, 8)
	pos32 := int32(12345) << 16
	neg32 := int32(-23456) << 16
	binary.LittleEndian.PutUint32(i32[0:4], uint32(pos32))
	binary.LittleEndian.PutUint32(i32[4:8], uint32(neg32))
	convertToS16LE(i32, dst, 1, 2, 2, 32, false)
	if int16(binary.LittleEndian.Uint16(dst[0:2])) != 12345 || int16(binary.LittleEndian.Uint16(dst[2:4])) != -23456 {
		t.Fatalf("int32 conversion mismatch")
	}

	// 3. Int24 PCM
	i24 := []byte{0x00, 0x39, 0x30, 0x00, 0xC7, 0xCF} // +0x3039 = 12345, -0x3039 = -12345
	convertToS16LE(i24, dst, 1, 2, 2, 24, false)
	if int16(binary.LittleEndian.Uint16(dst[0:2])) != 12345 || int16(binary.LittleEndian.Uint16(dst[2:4])) != -12345 {
		t.Fatalf("int24 conversion mismatch: L=%d R=%d", int16(binary.LittleEndian.Uint16(dst[0:2])), int16(binary.LittleEndian.Uint16(dst[2:4])))
	}
}

func TestGetCurrentCursorCSS(t *testing.T) {
	css := GetCurrentCursorCSS()
	t.Logf("Current Windows cursor CSS: %q", css)
	if css == "" {
		t.Fatal("expected non-empty cursor CSS")
	}
}

func TestPrivacyScreenAndUserFolders(t *testing.T) {
	kf := GetKnownUserFolders()
	if kf.Home == "" || kf.Desktop == "" {
		t.Fatalf("expected valid known folders, got %+v", kf)
	}
	st := GetAppInstallStatus()
	if st.CurrentExePath == "" {
		t.Fatalf("expected non-empty CurrentExePath, got %+v", st)
	}

	ps := NewPrivacyScreen()
	if err := ps.SetEnabled(true); err != nil {
		t.Fatalf("PrivacyScreen SetEnabled(true) failed: %v", err)
	}
	if !ps.Enabled() {
		t.Fatal("PrivacyScreen should report Enabled() == true")
	}
	time.Sleep(120 * time.Millisecond)
	ps.Close()
	if ps.Enabled() {
		t.Fatal("PrivacyScreen should report Enabled() == false after Close")
	}
}

func TestComputeWindowBoundsDPIAndClamp(t *testing.T) {
	// 100% DPI on 1920x1040 work area -> exact logical dimensions
	w, h, minW, minH, maxW, maxH := computeScaledBounds(96, 1920, 1040, 980, 640, 800, 540, 1180, 760)
	if w != 980 || h != 640 || minW != 800 || minH != 540 || maxW != 1180 || maxH != 760 {
		t.Fatalf("96 DPI mismatch: got (%d,%d) min=(%d,%d) max=(%d,%d)", w, h, minW, minH, maxW, maxH)
	}

	// 150% DPI on 3840x2100 4K work area -> cleanly scaled 1.5x, capped well below full 4K void
	w, h, minW, minH, maxW, maxH = computeScaledBounds(144, 3840, 2100, 980, 640, 800, 540, 1180, 760)
	if w != 1470 || h != 960 || minW != 1200 || minH != 810 || maxW != 1770 || maxH != 1140 {
		t.Fatalf("144 DPI mismatch: got (%d,%d) min=(%d,%d) max=(%d,%d)", w, h, minW, minH, maxW, maxH)
	}

	// Small 1024x600 display -> safely clamped inside monitor work area minus margin
	w, h, minW, minH, maxW, maxH = computeScaledBounds(96, 1024, 600, 980, 640, 800, 540, 1180, 760)
	if maxW > 1024 || maxH > 600 || w > maxW || h > maxH || minW > maxW || minH > maxH {
		t.Fatalf("small screen clamp violated: got (%d,%d) min=(%d,%d) max=(%d,%d)", w, h, minW, minH, maxW, maxH)
	}
}

func TestFramelessChromeHelpers(t *testing.T) {
	if got := computeFramelessTop(100, false, 8); got != 100 {
		t.Fatalf("restored top mismatch: got %d want 100", got)
	}
	if got := computeFramelessTop(-8, true, 8); got != 0 {
		t.Fatalf("maximized top mismatch: got %d want 0", got)
	}

	// Negative coordinates on a monitor positioned left/above primary must preserve signed 16-bit halves.
	lp := packScreenPointLParam(-320, -12)
	gotX := int32(int16(lp & 0xFFFF))
	gotY := int32(int16((lp >> 16) & 0xFFFF))
	if gotX != -320 || gotY != -12 {
		t.Fatalf("packScreenPointLParam mismatch: got (%d,%d) want (-320,-12)", gotX, gotY)
	}

	cases := map[string]uintptr{
		"top":          htTop,
		"top-left":     htTopLeft,
		"top-right":    htTopRight,
		"left":         htLeft,
		"right":        htRight,
		"bottom":       htBottom,
		"bottom-left":  htBottomLeft,
		"bottom-right": htBottomRight,
		"unknown":      0,
	}
	for edge, want := range cases {
		if got := resizeHitTestFromEdge(edge); got != want {
			t.Fatalf("resizeHitTestFromEdge(%q) = %d, want %d", edge, got, want)
		}
	}

	var nilFS *FullscreenController
	if nilFS.IsFullscreen() {
		t.Fatal("nil FullscreenController must report false")
	}
}
