package peer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/turn/v5"
)

type Relay struct {
	Address string `json:"address"`
	ID      string `json:"id"`
}

type RelayConfig struct {
	Relay
	Key string `json:"key"`
}

func (r Relay) Valid() bool {
	h, p, err := net.SplitHostPort(r.Address)
	port, parseErr := strconv.Atoi(p)
	return err == nil && h != "" && !strings.ContainsAny(h, "/@ \r\n") && parseErr == nil && port > 0 && port < 65535 && ValidID(r.ID)
}

func RelayAddr(id string) string {
	if !ValidID(id) {
		return ""
	}
	return id[:32] + "." + id[32:] + ".airpane.invalid:9477"
}

type handshake struct {
	Target string
	Key    string
	Check  bool
}

type Broker struct {
	mu      sync.Mutex
	waiting map[string][]*standby
	key     string
}

func NewBroker(key string) *Broker {
	return &Broker{waiting: make(map[string][]*standby), key: key}
}

// The broker pairs outgoing sockets. Only the two computers terminate the
// inner TLS session carrying signaling, file transfers and clipboard data.
func (b *Broker) Serve(ctx context.Context, ln net.Listener, identity *Identity) error {
	config := identity.ServerTLS()
	defer ln.Close()
	cancel := context.AfterFunc(ctx, func() { ln.Close() })
	defer cancel()
	slots := make(chan struct{}, 512)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				c := tls.Server(conn, config)
				defer c.Close()
				stop := context.AfterFunc(ctx, func() { conn.Close() })
				defer stop()
				b.handle(ctx, c)
			}()
		default:
			conn.Close()
		}
	}
}

func (b *Broker) handle(ctx context.Context, c *tls.Conn) {
	_ = c.SetDeadline(time.Now().Add(8 * time.Second))
	var hello handshake
	if json.NewDecoder(io.LimitReader(c, 2048)).Decode(&hello) != nil || !ValidID(hello.Target) {
		return
	}
	id := Fingerprint(c.ConnectionState().PeerCertificates[0])
	if hello.Key != "" {
		if id != hello.Target || len(b.key) < 20 || subtle.ConstantTimeCompare([]byte(hello.Key), []byte(b.key)) != 1 {
			return
		}
		if hello.Check {
			_, _ = c.Write([]byte{1})
			return
		}
		s := &standby{Conn: c, done: make(chan struct{})}
		b.mu.Lock()
		if len(b.waiting[id]) >= 12 {
			b.mu.Unlock()
			return
		}
		b.waiting[id] = append(b.waiting[id], s)
		b.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-s.done:
			return
		case <-time.After(40 * time.Second):
		}
		b.mu.Lock()
		for j, current := range b.waiting[id] {
			if current == s {
				list := b.waiting[id]
				b.waiting[id] = append(list[:j], list[j+1:]...)
				if len(b.waiting[id]) == 0 {
					delete(b.waiting, id)
				}
				b.mu.Unlock()
				return
			}
		}
		b.mu.Unlock()
		// An active tunnel owns this connection until its copy loop ends.
		<-s.done
		return
	}
	b.mu.Lock()
	list := b.waiting[hello.Target]
	if len(list) == 0 {
		b.mu.Unlock()
		return
	}
	s := list[len(list)-1]
	if len(list) == 1 {
		delete(b.waiting, hello.Target)
	} else {
		b.waiting[hello.Target] = list[:len(list)-1]
	}
	b.mu.Unlock()
	defer close(s.done)
	_ = s.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := s.Write([]byte{1}); err != nil {
		return
	}
	if _, err := c.Write([]byte{1}); err != nil {
		return
	}
	_ = s.SetDeadline(time.Time{})
	_ = c.SetDeadline(time.Time{})
	go func() {
		_, _ = io.Copy(s, c)
		s.Close()
	}()
	_, _ = io.Copy(c, s)
}

type standby struct {
	net.Conn
	done chan struct{}
}

func (i *Identity) relaySocket(ctx context.Context, r Relay, target, key string) (net.Conn, error) {
	return i.openSocket(ctx, r, handshake{Target: target, Key: key})
}

func (i *Identity) CheckRelay(ctx context.Context, cfg RelayConfig) error {
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	c, err := i.openSocket(ctx, cfg.Relay, handshake{Target: i.ID, Key: cfg.Key, Check: true})
	if err != nil {
		return err
	}
	return c.Close()
}

func (i *Identity) openSocket(ctx context.Context, r Relay, hello handshake) (net.Conn, error) {
	d := tls.Dialer{Config: i.ClientTLS(r.ID), NetDialer: &net.Dialer{Timeout: 6 * time.Second}}
	c, err := d.DialContext(ctx, "tcp", r.Address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	_ = c.SetDeadline(time.Now().Add(48 * time.Second))
	if err := json.NewEncoder(c).Encode(hello); err != nil {
		c.Close()
		return nil, err
	}
	var ready [1]byte
	if _, err := io.ReadFull(c, ready[:]); err != nil || ready[0] != 1 {
		c.Close()
		return nil, errors.New("异地电脑未在线或中继配置无效")
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

func (l *Listener) Register(ctx context.Context, i *Identity, cfg RelayConfig) {
	for n := 0; n < 3; n++ {
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(n) * 350 * time.Millisecond):
			}
			for ctx.Err() == nil {
				started := time.Now()
				c, err := i.relaySocket(ctx, cfg.Relay, i.ID, cfg.Key)
				if err == nil {
					l.deliver(tls.Server(c, l.tls))
					continue
				}
				if time.Since(started) > 35*time.Second {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
		}()
	}
}

func (i *Identity) Transport(expected string, r Relay) *http.Transport {
	tr := &http.Transport{
		TLSClientConfig: i.ClientTLS(expected), TLSHandshakeTimeout: 6 * time.Second,
		IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 4,
	}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if ValidID(expected) && addr == RelayAddr(expected) && r.Valid() {
			return i.relaySocket(ctx, r, expected, "")
		}
		dialer := net.Dialer{Timeout: 5 * time.Second}
		return dialer.DialContext(ctx, network, addr)
	}
	return tr
}

type ICE struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username"`
	Credential string   `json:"credential"`
}

func (cfg RelayConfig) ICE() *ICE {
	if !cfg.Valid() || len(cfg.Key) < 20 {
		return nil
	}
	user, pass, err := turn.GenerateLongTermTURNRESTCredentials(cfg.Key, rand.Text(), 24*time.Hour)
	if err != nil {
		return nil
	}
	base := "turn:" + cfg.Address
	host, port, _ := net.SplitHostPort(cfg.Address)
	n, _ := strconv.Atoi(port)
	tcp := "turn:" + net.JoinHostPort(host, strconv.Itoa(n+1))
	return &ICE{URLs: []string{base + "?transport=udp", tcp + "?transport=tcp"}, Username: user, Credential: pass}
}
