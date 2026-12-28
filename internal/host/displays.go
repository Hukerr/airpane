//go:build windows

package host

import (
	"context"
	"slices"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// Windows can renumber displays after a dock change. Keep the same display
// name where possible, then fall back to the primary screen.
func resolveDisplay(displays []protocol.DisplayInfo, old protocol.DisplayInfo) protocol.DisplayInfo {
	if len(displays) == 0 {
		return old
	}
	selected := displays[0]
	for _, d := range displays {
		if (old.Name != "" && d.Name == old.Name) || (old.Name == "" && d.ID == old.ID) {
			return d
		}
		if d.Primary {
			selected = d
		}
	}
	return selected
}

// A minimized viewer can still be receiving audio. Only a running
// video pipeline needs periodic DXGI enumeration and display updates.
func (s *Server) hasActiveVideo() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, session := range s.sessions {
		session.mu.Lock()
		active := !session.closed && !session.paused && session.videoPipe != nil
		session.mu.Unlock()
		if active {
			return true
		}
	}
	return false
}

func (s *Server) watchDisplays(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	var previous []protocol.DisplayInfo
	var wasLocked bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !s.hasActiveVideo() {
			previous = nil
			continue
		}
		locked := winapi.SessionLocked()
		current, err := s.getDisplaysCached(true)
		changed := locked != wasLocked
		if !changed && (err != nil || len(current) == 0 || slices.Equal(previous, current)) {
			continue
		}
		wasLocked = locked
		previous = current
		s.mu.RLock()
		active := make([]*Session, 0, len(s.sessions))
		for _, session := range s.sessions {
			active = append(active, session)
		}
		s.mu.RUnlock()
		for _, session := range active {
			session.refreshDisplay(current, locked, changed)
		}
	}
}

func (s *Session) refreshDisplay(displays []protocol.DisplayInfo, locked, changed bool) {
	s.videoMu.Lock()
	defer s.videoMu.Unlock()
	s.mu.Lock()
	old, cfg := s.display, s.cfg
	active := !s.closed && !s.paused && s.videoPipe != nil
	s.mu.Unlock()
	if !active {
		return
	}
	next := resolveDisplay(displays, old)
	if changed || next != old {
		s.injector.ReleaseAll()
		if !locked {
			s.restartVideoLocked(next, cfg)
		}
	}
	s.pushStatus()
}
