//go:build windows

package winapi

import (
	"os"
	"testing"

	"airpane/internal/protocol"
)

// Never send input to a live desktop.
func mockInjector() *InputInjector {
	i := NewInputInjector()
	i.writeKeys = func(k []winKeybdInput) int { return len(k) }
	i.writeMouse = func(mouseInput) bool { return true }
	return i
}

func TestInputMouseAllocations(t *testing.T) {
	inj := mockInjector()
	var count int
	inj.writeMouse = func(mi mouseInput) bool {
		if mi.DwFlags&mouseEventfAbsolute != 0 {
			count++
		}
		return true
	}
	d := protocol.DisplayInfo{Width: 1920, Height: 1080}
	n := testing.AllocsPerRun(100, func() { inj.MoveMouseAbsolute(d, 0.3, 0.6) })
	if n != 0 || count < 100 {
		t.Fatalf("mouse events=%d, allocations per move=%v", count, n)
	}
}

func TestInputTaskManagerCombo(t *testing.T) {
	for accepted := 0; accepted <= 6; accepted++ {
		inj := mockInjector()
		var batch []winKeybdInput
		inj.writeKeys = func(in []winKeybdInput) int {
			if batch != nil {
				t.Fatal("shortcut split across multiple calls")
			}
			batch = in
			return accepted
		}
		if inj.Combo(0xa2, 0xa0, 0x1b) != (accepted == 6) || len(batch) != 6 {
			t.Fatalf("incorrect result when Windows accepted %d records", accepted)
		}
		for i, vk := range []uint16{0xa2, 0xa0, 0x1b, 0x1b, 0xa0, 0xa2} {
			if batch[i].Type != inputKeyboard || batch[i].Ki.WVk != vk || (batch[i].Ki.DwFlags&keyEventfKeyUp != 0) != (i >= 3) {
				t.Fatalf("record %d: %+v", i, batch[i])
			}
		}
		want := min(accepted, 6-accepted)
		if len(inj.heldKeys) != want || len(inj.retryKeys) != want {
			t.Fatalf("%d records accepted, waiting for %d releases, want %d", accepted, len(inj.retryKeys), want)
		}
		left := map[uint16]bool{}
		for _, k := range batch[:want] {
			left[k.Ki.WVk] = true
		}
		inj.writeKeys = func(in []winKeybdInput) int {
			if len(in) != 1 || !left[in[0].Ki.WVk] || in[0].Ki.DwFlags&keyEventfKeyUp == 0 {
				t.Fatalf("unwanted retry: %+v", in)
			}
			delete(left, in[0].Ki.WVk)
			return 1
		}
		inj.release(true)
		inj.ReleaseAll()
		if len(left)+len(inj.retryKeys)+len(inj.heldKeys) != 0 {
			t.Fatal("modifier stuck")
		}
	}
}

func TestInputFocusRecovery(t *testing.T) {
	inj := mockInjector()
	monitor := InputMonitor{}
	reads := 0
	compare := func(pid uint32) bool { reads++; return pid == 90 }
	observe := func(pid uint32) string { return monitor.observe(inj, uintptr(pid), pid, compare) }
	inj.KeyEvent(0xa3, 0x1d, true, true)
	inj.MouseButton(protocol.DisplayInfo{}, 4, true, false, 0, 0)
	inj.writeKeys = func([]winKeybdInput) int { return 0 }
	inj.writeMouse = func(mouseInput) bool { return false }
	inj.KeyEvent(0xa3, 0x1d, false, true)
	inj.MouseButton(protocol.DisplayInfo{}, 4, false, false, 0, 0)
	inj.KeyEvent(0x58, 0x2d, true, false)
	inj.MouseButton(protocol.DisplayInfo{}, 0, true, false, 0, 0)
	keys, buttons := 0, 0
	inj.writeKeys = func(in []winKeybdInput) int {
		keys++
		if len(in) != 1 || in[0].Ki.WVk != 0xa3 || in[0].Ki.WScan != 0x1d || in[0].Ki.DwFlags != keyEventfExtendedKey|keyEventfKeyUp {
			t.Fatalf("wrong key: %+v", in)
		}
		return 1
	}
	inj.writeMouse = func(in mouseInput) bool {
		buttons++
		if in.DwFlags != mouseEventfXUp || in.MouseData != xButton2 {
			t.Fatalf("wrong button: %+v", in)
		}
		return true
	}
	if observe(90) != "higher" || observe(90) != "higher" || observe(0) != "higher" || reads != 1 || keys+buttons != 0 {
		t.Fatal("retry during elevated focus, or repeated token reads")
	}
	if observe(91) != "" || observe(91) != "" || keys != 1 || buttons != 1 || reads != 2 {
		t.Fatal("desktop focus did not release keys and clear the warning exactly once")
	}
}

func TestInputBlockedEvents(t *testing.T) {
	inj := mockInjector()
	attempts := 0
	inj.writeKeys = func(in []winKeybdInput) int { attempts++; return 0 }
	inj.SendUnicodeText("测试\nabc")
	inj.MoveMouseRelative(2, 3)
	failed := inj.lastFailure.Load()
	if attempts != 1 || failed == 0 || inputStatus(false, failed, failed+3999) != "blocked" || inputStatus(false, failed, failed+4000) != "" || inputStatus(true, failed, failed) != "higher" {
		t.Fatal("blocked text or status lifetime")
	}
	inj.KeyEvent(0x41, 0x1e, true, false)
	inj.ReleaseAll()
	if attempts != 2 {
		t.Fatal("unaccepted key retried")
	}
	inj.writeKeys = func(k []winKeybdInput) int { return len(k) }
	inj.KeyEvent(0x42, 0x30, true, false)
	if inj.lastFailure.Load() != 0 {
		t.Fatal("success left a stale warning")
	}
	inj.writeKeys = func([]winKeybdInput) int { return 0 }
	inj.ReleaseAll()
	inj.writeKeys = func(k []winKeybdInput) int { return len(k) }
	inj.KeyEvent(0x42, 0x30, true, false)
	inj.release(true)
	if len(inj.heldKeys) != 1 || len(inj.retryKeys) != 0 {
		t.Fatal("failed release interrupted a new key press")
	}
}

func TestInputOwnIntegrity(t *testing.T) {
	if self := ownIntegrity(); self == 0 || processIntegrity(uint32(os.Getpid())) != self {
		t.Fatalf("cannot read own Windows integrity level (%x)", self)
	}
}
