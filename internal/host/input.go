//go:build windows

package host

import (
	"context"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"github.com/pion/webrtc/v4"
)

// Runs alongside the cursor watcher. Send state transitions on the reliable
// channel, without restarting video or collecting window names.
func (s *Session) monitorInput(ctx context.Context) {
	var monitor winapi.InputMonitor
	var notified *webrtc.DataChannel
	var last string
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.mu.Lock()
		dc := s.controlDC
		s.mu.Unlock()
		if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			continue
		}
		issue := ""
		if s.server.cfgStore.Get().AllowControl {
			issue = monitor.Status(s.injector)
		}
		if ctx.Err() == nil && (notified != dc || last != issue) {
			s.SendControl(protocol.ControlMessage{Type: "input_status", Text: issue})
			notified, last = dc, issue
		}
	}
}

// Only a click from an authorized viewer requests Explorer's Show Desktop.
// Keep COM off the input channel and throttle repeated clicks.
func (s *Session) requestDesktop() {
	s.mu.Lock()
	if s.closed || s.paused || time.Since(s.lastDesktopRequest) < 2*time.Second {
		s.mu.Unlock()
		return
	}
	s.lastDesktopRequest = time.Now()
	s.mu.Unlock()
	s.injector.ReleaseAll()
	go func() {
		if s.IsClosed() || !s.server.cfgStore.Get().AllowControl || winapi.SessionLocked() {
			return
		}
		if err := winapi.ShowDesktop(); err != nil {
			s.SendControl(protocol.ControlMessage{Type: "error", Error: "无法显示桌面，请在被控电脑按 Alt+Tab 切回普通窗口"})
		}
	}()
}
