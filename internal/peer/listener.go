package peer

import (
	"bufio"
	"crypto/tls"
	"net"
	"sync"
	"time"

	"airpane/internal/lan"
)

// Accept the existing LAN discovery HTTP ping and TLS on the same port.
// Classification runs off the accept loop so a slow sender cannot block it.
type Listener struct {
	net.Listener
	tls    *tls.Config
	ready  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func Listen(ln net.Listener, config *tls.Config) *Listener {
	l := &Listener{Listener: ln, tls: config, ready: make(chan net.Conn), closed: make(chan struct{})}
	go func() {
		defer l.Close()
		slots := make(chan struct{}, 64)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if remote, ok := conn.RemoteAddr().(*net.TCPAddr); !ok || !lan.Allowed(remote.IP) {
				conn.Close()
				continue
			}
			select {
			case slots <- struct{}{}:
				go func() {
					defer func() { <-slots }()
					_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
					reader := bufio.NewReader(conn)
					b, err := reader.Peek(1)
					if err != nil {
						conn.Close()
						return
					}
					_ = conn.SetReadDeadline(time.Time{})
					var client net.Conn = &bufferedConn{conn, reader}
					if b[0] == 22 {
						client = tls.Server(client, config)
					}
					l.deliver(client)
				}()
			default:
				conn.Close()
			}
		}
	}()
	return l
}

func (l *Listener) deliver(c net.Conn) {
	select {
	case l.ready <- c:
	case <-l.closed:
		c.Close()
	}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.ready:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() {
		close(l.closed)
		l.Listener.Close()
	})
	return nil
}
