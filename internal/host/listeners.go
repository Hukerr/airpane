//go:build windows

package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"airpane/internal/discovery"
	"airpane/internal/peer"
	"airpane/internal/protocol"
	"golang.org/x/sys/windows"
)

// On Windows a wildcard dual-stack listen can succeed even though a prior
// IPv4 listener still receives all IPv4 traffic. Bind each family explicitly.
func listenHost(port int) ([]net.Listener, error) {
	v4, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4zero, Port: port})
	if err != nil {
		return nil, err
	}
	listeners := []net.Listener{v4}
	v6, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6unspecified, Port: v4.Addr().(*net.TCPAddr).Port})
	if err == nil {
		listeners = append(listeners, v6)
	} else if errors.Is(err, windows.WSAEADDRINUSE) {
		v4.Close()
		return nil, err
	}
	return listeners, nil
}

func (s *Server) serveHost(listeners []net.Listener) {
	for _, ln := range listeners {
		checked := peer.Listen(ln, s.identity.ServerTLS())
		go func() { _ = s.httpServer.Serve(checked) }()
	}
}

func (s *Server) startDiscovery(ctx context.Context, port int) error {
	err := discovery.StartResponder(ctx, port, func() protocol.DiscoveryPacket {
		hostname, _ := os.Hostname()
		ip, mac := s.getLANInfoCached(false)
		return protocol.DiscoveryPacket{PeerID: s.IdentityID(), Hostname: hostname, IP: ip, MAC: mac, Port: s.activePort(), Version: protocol.Version}
	})
	s.mu.Lock()
	s.discoverOK = err == nil
	s.mu.Unlock()
	return err
}

// Only retry unavailable sockets. HTTP Shutdown tracks both listeners, and
// closing the temporary listeners leaves accepted transfers and sessions alone.
func (s *Server) recoverPorts(ctx context.Context, cfg Config, temporary []net.Listener, retryDiscovery bool) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for len(temporary) > 0 || retryDiscovery {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if s.stopping.Load() {
			return
		}
		changed := false
		if len(temporary) > 0 {
			if listeners, err := listenHost(cfg.Port); err == nil {
				s.serveHost(listeners)
				s.mu.Lock()
				s.boundPort = cfg.Port
				s.portConflict = false
				s.mu.Unlock()
				for _, ln := range temporary {
					_ = ln.Close()
				}
				temporary = nil
				appendHostLog(fmt.Sprintf("restored TCP port %d", cfg.Port))
				changed = true
			}
		}
		if retryDiscovery && s.startDiscovery(ctx, cfg.DiscoverPort) == nil {
			retryDiscovery = false
			appendHostLog(fmt.Sprintf("restored LAN discovery on UDP %d", cfg.DiscoverPort))
			changed = true
		}
		if changed {
			s.notifyStateChanged()
		}
	}
}
