//go:build windows

package host

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"airpane/internal/peer"
)

func (s *Server) IdentityID() string {
	if s.identity == nil {
		return ""
	}
	return s.identity.ID
}

func (s *Server) grants() []peer.Grant {
	if s.identity == nil {
		return nil
	}
	return s.identity.Grants()
}

func (s *Server) Identity() *peer.Identity { return s.identity }

func (s *Server) authorizedID(r *http.Request) string {
	if s.identity != nil && r.TLS != nil && len(r.TLS.PeerCertificates) == 1 {
		id := peer.Fingerprint(r.TLS.PeerCertificates[0])
		if s.identity.Allowed(id) {
			return id
		}
	}
	return ""
}

// Only an authenticated client can update its own label. An older client
// sends no header, so retain the original grant name in that case.
func (s *Server) refreshClientName(r *http.Request) {
	encoded := r.Header.Get("X-AirPane-Device-Name")
	if encoded == "" || len(encoded) > 256 {
		return
	}
	id := s.authorizedID(r)
	if id == "" {
		return
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return
	}
	if name, err := normalizeDeviceName(string(data)); err == nil && name != "" {
		_ = s.identity.RenameGrant(id, name)
	}
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
		http.Error(w, "请使用加密连接", http.StatusForbidden)
		return
	}
	var req struct {
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "设备名称无效", http.StatusBadRequest)
		return
	}
	name, err := normalizeDeviceName(req.Name)
	if err != nil || name == "" {
		http.Error(w, "设备名称无效", http.StatusBadRequest)
		return
	}
	grant := peer.Grant{ID: peer.Fingerprint(r.TLS.PeerCertificates[0]), Name: name}
	accept := func(w http.ResponseWriter, r *http.Request) {
		if err := s.identity.Authorize(grant, req.Token); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		s.handleInfo(w, r)
	}
	if req.Token != "" {
		accept(w, r)
		return
	}
	cfg := s.cfgStore.Get()
	if cfg.PairedOnly || cfg.PIN == "" {
		w.Header().Set("X-AirPane-Pairing", "invite")
		http.Error(w, "请使用对方新生成的一次性配对码", http.StatusForbidden)
		return
	}
	s.withPIN(accept)(w, r)
}

func (s *Server) Revoke(id string) error {
	if !peer.ValidID(id) {
		return errors.New("无效的设备")
	}
	if err := s.identity.Revoke(id); err != nil {
		return err
	}
	s.mu.RLock()
	var active []*Session
	for _, sess := range s.sessions {
		if sess.peerID == id {
			active = append(active, sess)
		}
	}
	s.mu.RUnlock()
	for _, sess := range active {
		sess.Close()
	}
	return nil
}
