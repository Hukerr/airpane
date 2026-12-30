//go:build windows

package host

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/pion/ice/v4"

	"airpane/internal/discovery"
	"airpane/internal/lan"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// The Windows firewall can select an adapter and a prefix, but not a Wi-Fi
// network ID. Keep an independent user grant and recheck NLM on every new
// connection, discovery response and keep-alive request. Outbound clients
// don't consult this host-only policy.
func (s *Server) sharedLAN() (winapi.LANProfile, bool) {
	token := s.cfgStore.Get().SharedNetwork
	if token == "" {
		return winapi.LANProfile{}, false
	}
	p, err := s.resolveLAN(token)
	return p, err == nil && p.Token == token && len(p.Nets) > 0
}

// Pairing invitations must not advertise addresses on other adapters.
func (s *Server) ShareEndpoints() []protocol.NetworkEndpoint {
	p, ok := s.sharedLAN()
	if !ok {
		return nil
	}
	return discovery.Endpoints(p.Nets, s.activePort())
}

func (s *Server) NetworkAccess() (winapi.LANAccess, error) {
	access, err := s.LANPorts().Inspect()
	token := s.cfgStore.Get().SharedNetwork
	for i := range access.Networks {
		p := &access.Networks[i]
		p.Ready = p.Ready && p.Token == token
	}
	return access, err
}

func (s *Server) AllowNetwork(token string, ordinaryChoice bool) error {
	ports := s.LANPorts()
	if err := ports.Request(token); err != nil {
		return err
	}
	if p, err := s.resolveLAN(token); err != nil || p.Token != token || ports != s.LANPorts() {
		return winapi.ErrNetworkChanged
	}
	if err := s.cfgStore.Update(func(c *Config) {
		c.SharedNetwork = token
		if ordinaryChoice {
			c.ControlPrompted = true
		}
	}); err != nil {
		return errors.New("防火墙已配置，但未能保存共享权限，请重试")
	}
	s.cacheMu.Lock()
	s.cachedIPAt, s.cachedEndpAt = time.Time{}, time.Time{}
	s.cacheMu.Unlock()
	s.recheckConnections()
	s.notifyStateChanged()
	return nil
}

// The local socket and peer must be on the same network of the approved
// adapter, even if another NIC has an overlapping private address range.
func matchesLAN(nets lan.Networks, local, remote net.IP) bool {
	if !lan.LocalIP(remote) || remote.IsLoopback() {
		return false
	}
	for _, nic := range nets {
		if nic.Network.IP.Equal(local) && nic.Network.Contains(remote) {
			return true
		}
	}
	return false
}

func (s *Server) allowTCP(local, remote net.IP) (winapi.LANProfile, bool) {
	if remote.IsLoopback() {
		return winapi.LANProfile{}, local.IsLoopback()
	}
	if !lan.LocalIP(remote) || !lan.LocalIP(local) || local.IsLoopback() {
		return winapi.LANProfile{}, false
	}
	p, ok := s.sharedLAN()
	return p, ok && matchesLAN(p.Nets, local, remote)
}

func (s *Server) discoveryReply(remote net.IP, index int) (protocol.DiscoveryPacket, bool) {
	var ip, mac string
	if remote.IsLoopback() {
		ip = remote.String()
	} else {
		p, ok := s.sharedLAN()
		if !ok || index == 0 || index != p.Index || !lan.LocalIP(remote) {
			return protocol.DiscoveryPacket{}, false
		}
		for _, nic := range p.Nets {
			if nic.Network.Contains(remote) {
				ip, mac = nic.Network.IP.String(), nic.MAC
				break
			}
		}
		if ip == "" {
			return protocol.DiscoveryPacket{}, false
		}
	}
	hostname := s.cfgStore.Get().DisplayName()
	return protocol.DiscoveryPacket{PeerID: s.IdentityID(), Hostname: hostname, IP: ip, MAC: mac, Port: s.activePort(), Version: protocol.Version}, true
}

type networkListener struct {
	net.Listener
	s *Server
}

type sharedConn struct {
	net.Conn
	s *Server
}

func (c *sharedConn) Close() error {
	c.s.inbound.Delete(c)
	return c.Conn.Close()
}

// Enforce the grant before even reading the TLS handshake or HTTP ping.
func (l networkListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		local, remote := conn.LocalAddr().(*net.TCPAddr), conn.RemoteAddr().(*net.TCPAddr)
		p, ok := l.s.allowTCP(local.IP, remote.IP)
		if !ok {
			conn.Close()
			continue
		}
		if remote.IP.IsLoopback() {
			return conn, nil
		}
		c := &sharedConn{conn, l.s}
		l.s.inbound.Store(c, p.Token)
		return c, nil
	}
}

type requestLANKey struct{}

func (s *Server) withNetworkPolicy(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.updateGate.TryRLock() {
			http.Error(w, "AirPane 正在更新，请稍后重试", http.StatusServiceUnavailable)
			return
		}
		defer s.updateGate.RUnlock()
		remote := net.ParseIP(remoteIPKey(r.RemoteAddr))
		var local net.IP
		if addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
			local = addr.IP
		} else if remote.IsLoopback() {
			local = remote
		}
		profile, ok := s.allowTCP(local, remote)
		if !ok {
			http.Error(w, "仅允许已确认的局域网连接", http.StatusForbidden)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), requestLANKey{}, profile)))
	}
}

// Long-lived file transfers and WebRTC sessions may outlast TCP signalling.
// Revalidate once per tick while in use, never on the media packet hot path.
func (s *Server) watchNetwork(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.recheckConnections()
		}
	}
}

func (s *Server) recheckConnections() {
	var checked bool
	var live winapi.LANProfile
	valid := func(token string) bool {
		if !checked {
			if p, ok := s.sharedLAN(); ok {
				live = p
			}
			checked = true
		}
		return token != "" && token == live.Token
	}
	s.inbound.Range(func(k, v any) bool {
		conn := k.(*sharedConn)
		if !valid(v.(string)) || !matchesLAN(live.Nets, conn.LocalAddr().(*net.TCPAddr).IP, conn.RemoteAddr().(*net.TCPAddr).IP) {
			conn.Close()
		}
		return true
	})
	s.mu.RLock()
	var sessions []*Session
	for _, sess := range s.sessions {
		if sess.networkToken != "" {
			sessions = append(sessions, sess)
		}
	}
	s.mu.RUnlock()
	for _, sess := range sessions {
		if !valid(sess.networkToken) {
			sess.Close()
		}
	}
}

// Pion gathers from a shared mux directly, bypassing SetIPFilter.
type scopedMux struct {
	ice.UDPMux
	local func(net.IP) bool
}

func (m scopedMux) GetListenAddresses() []net.Addr {
	var result []net.Addr
	for _, addr := range m.UDPMux.GetListenAddresses() {
		if a, ok := addr.(*net.UDPAddr); ok && m.local(a.IP) {
			result = append(result, addr)
		}
	}
	return result
}

func localCandidate(nets lan.Networks, ip net.IP) bool {
	if len(nets) == 0 {
		return ip.IsLoopback()
	}
	for _, nic := range nets {
		if nic.Network.IP.Equal(ip) {
			return true
		}
	}
	return false
}
