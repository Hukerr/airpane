//go:build windows

package host

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"airpane/internal/protocol"
)

// The live WebRTC test must never replace the desktop user's clipboard.
type testClipboard struct{ writes chan string }

func (*testClipboard) Watch(context.Context, func() bool, func(string), func([]byte)) {}
func (*testClipboard) ApplyRemote(string) error                                       { return errors.New("unexpected legacy write") }
func (*testClipboard) ApplyRemoteImage(io.Reader) error                               { return errors.New("unexpected image") }
func (c *testClipboard) CopyForSession(text string) error {
	select {
	case c.writes <- text:
		return nil
	default:
		return errors.New("clipboard busy")
	}
}

func TestClipboardReceipt(t *testing.T) {
	const sample = "帮我检查这个改动。\r\nDon't send! 🔎"
	for _, tc := range []struct {
		name, text           string
		denied, locked, busy bool
		want                 string
	}{
		{"success", sample, false, false, false, ""},
		{"limit", strings.Repeat("语", protocol.MaxSessionTextBytes/3), false, false, false, ""},
		{"denied", sample, true, false, false, "操控"},
		{"locked", sample, false, true, false, "锁屏"},
		{"busy", sample, false, false, true, "重试"},
		{"oversize", strings.Repeat("语", protocol.MaxSessionTextBytes/3+1), false, false, false, "过长"},
		{"empty", "", false, false, false, "为空"},
		{"embedded nul", "abc\x00def", false, false, false, "无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			msg := protocol.ControlMessage{Type: "clipboard", Text: tc.text, TS: 71}
			reply := clipboardReceipt(msg, !tc.denied, tc.locked, func(text string) error {
				calls++
				if text != tc.text {
					t.Fatal("clipboard text changed")
				}
				if tc.busy {
					return errors.New("do not echo this")
				}
				return nil
			})
			if reply.Type != "clipboard_ack" || reply.TS != msg.TS || reply.Text != "" ||
				(reply.Error == "") != (tc.want == "") || !strings.Contains(reply.Error, tc.want) {
				t.Fatalf("bad receipt: %+v", reply)
			}
			wantCalls := 0
			if tc.want == "" || tc.busy {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("writes=%d, want %d", calls, wantCalls)
			}
		})
	}
}
