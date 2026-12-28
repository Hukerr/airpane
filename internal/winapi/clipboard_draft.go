//go:build windows

package winapi

import (
	"strconv"

	"golang.org/x/sys/windows"
)

// Some voice IMEs insert text by temporarily pasting it. Each AirPane client
// runs in its own process, so a JS flag in one window cannot stop another
// session (or the local host) from forwarding that temporary clipboard.
const draftScope = `Local\AirPane.ClipboardDraft.v1`

// ClipboardDraft is owned by one client window on its UI thread. The named
// events are lifetime markers only. Windows releases them on process exit.
type ClipboardDraft struct {
	open, last windows.Handle
	start      uint32
}

func holdDraft(name string) (windows.Handle, error) {
	ptr, _ := windows.UTF16PtrFromString(name)
	h, err := windows.CreateEventEx(nil, ptr, 0, windows.SYNCHRONIZE)
	if h != 0 {
		return h, nil // Another editor may already hold the same marker.
	}
	return 0, err
}

func draftExists(name string) bool {
	ptr, _ := windows.UTF16PtrFromString(name)
	h, err := windows.OpenEvent(windows.SYNCHRONIZE, false, ptr)
	if h == 0 {
		return err != windows.ERROR_FILE_NOT_FOUND
	}
	windows.CloseHandle(h)
	return true
}

func draftSequence(scope string, seq uint32) string {
	return scope + "." + strconv.FormatUint(uint64(seq), 10)
}

func privateClipboard(scope string, seq uint32) bool {
	return draftExists(scope) || draftExists(draftSequence(scope, seq))
}

func (d *ClipboardDraft) SetActive(active bool) error {
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	return d.setActive(draftScope, active, uint32(seq))
}

func (d *ClipboardDraft) setActive(scope string, active bool, seq uint32) error {
	if active == (d.open != 0) {
		return nil
	}
	if active {
		h, err := holdDraft(scope)
		d.open, d.start = h, seq
		return err
	}
	// A user may dismiss the dialog before the next poll. Mark just the
	// final clipboard sequence, so a normal copy immediately afterwards works.
	var err error
	if seq != d.start {
		if d.last != 0 {
			windows.CloseHandle(d.last)
		}
		d.last, err = holdDraft(draftSequence(scope, seq))
	}
	windows.CloseHandle(d.open)
	d.open = 0
	return err
}

func (d *ClipboardDraft) Close() {
	for _, h := range []windows.Handle{d.open, d.last} {
		if h != 0 {
			windows.CloseHandle(h)
		}
	}
	*d = ClipboardDraft{}
}
