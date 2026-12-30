//go:build windows

package host

// Keep admission closed from the last idle check through server shutdown.
// Every incoming HTTP operation, including the full streaming request body,
// holds a read lock. Established WebRTC sessions outlive the request.
func (s *Server) BeginUpdate() bool {
	if !s.updateGate.TryLock() {
		return false
	}
	if !s.BeginLoginChange() {
		s.updateGate.Unlock()
		return false
	}
	return true
}

func (s *Server) EndUpdate() {
	s.EndLoginChange()
	s.updateGate.Unlock()
}
