//go:build windows

package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
		http.Error(w, "请使用加密连接", http.StatusForbidden)
		return
	}
	var req struct {
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || strings.TrimSpace(req.Name) == "" {
		http.Error(w, "设备名称无效", http.StatusBadRequest)
		return
	}
	grant := peer.Grant{ID: peer.Fingerprint(r.TLS.PeerCertificates[0]), Name: req.Name}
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
		http.Error(w, "请使用对方新生成的一次性连接码", http.StatusForbidden)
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

func (s *Server) RefreshRelay() {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	if s.stopRelay != nil {
		s.stopRelay()
		s.stopRelay = nil
	}
	cfg := s.cfgStore.Get()
	if !cfg.Relay.Valid() || len(cfg.Relay.Key) < 20 || cfg.LANAndVPNOnly || s.peerListener == nil {
		return
	}
	ctx, stop := context.WithCancel(s.serviceCtx)
	s.stopRelay = stop
	s.peerListener.Register(ctx, s.identity, cfg.Relay)
}
