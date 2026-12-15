//go:build windows

package hub

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"airpane/internal/host"
	"airpane/internal/peer"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

type invitation struct {
	PeerID    string     `json:"id"`
	Name      string     `json:"name"`
	Token     string     `json:"token"`
	Addresses []string   `json:"addresses"`
	Relay     peer.Relay `json:"relay"`
}

func (d *daemonController) savedPeer(id string) (SavedDevice, bool) {
	if id != "" {
		for _, dev := range d.devices.List() {
			if dev.PeerID == id {
				return dev, true
			}
		}
	}
	return SavedDevice{}, false
}

func (d *daemonController) secureProbe(ctx context.Context, addr, id, pin, token string, relay peer.Relay) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	kind, label, _ := protocol.ClassifyHostAddr(addr)
	if addr == peer.RelayAddr(id) {
		kind, label = "relay", "异地中继"
	}
	res := ProbeResult{ActiveAddr: addr, NetworkKind: kind, NetworkLabel: label}
	if !peer.ValidID(id) || d.local == nil || d.local.ID == id {
		res.ErrorCode, res.ErrorHint = "host_mismatch", "请选择另一台电脑"
		return res
	}
	transport := d.local.Transport(id, relay)
	defer transport.CloseIdleConnections()
	base := "https://" + addr
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/info", nil)
	if err != nil {
		res.ErrorCode, res.ErrorHint = "invalid", "电脑地址无效"
		return res
	}
	var resp *http.Response
	if token == "" {
		resp, err = transport.RoundTrip(req)
	}
	if err == nil && (token != "" || (resp.StatusCode == http.StatusUnauthorized && pin != "")) {
		if resp != nil {
			resp.Body.Close()
		}
		name, _ := os.Hostname()
		data, _ := json.Marshal(map[string]string{"name": name, "token": token})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/pair", strings.NewReader(string(data)))
		if err == nil {
			req.Header.Set("X-AirPane-PIN", pin)
			resp, err = transport.RoundTrip(req)
		}
	}
	if err != nil {
		res.ErrorCode, res.ErrorHint = classifyDialError(addr, err)
		if kind == "relay" {
			res.ErrorHint = "暂时连不上对方的中继，请确认对方在线"
		}
		return res
	}
	defer resp.Body.Close()
	res.Online = true
	res.RTTMs = int(time.Since(start).Milliseconds())
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		res.ErrorHint = strings.TrimSpace(string(body))
		res.ErrorCode = "auth_failed"
		res.NeedPIN = resp.StatusCode == http.StatusUnauthorized
		if resp.StatusCode == http.StatusTooManyRequests {
			res.ErrorCode = "rate_limited"
		}
		return res
	}
	var info protocol.HostInfo
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&info) != nil || info.PeerID != id {
		res.Online = false
		res.ErrorCode, res.ErrorHint = "host_mismatch", "电脑身份不匹配，请重新配对"
		return res
	}
	res.AuthOK, res.Info, res.Hostname, res.Version = true, &info, info.Hostname, info.Version
	if kind != "relay" {
		res.NetworkKind, res.NetworkLabel = resolveRouteMeta(addr, info.Endpoints)
	}
	return res
}

func (d *daemonController) pairInvite(ctx context.Context, code string) (ProbeResult, error) {
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(code), "AP1-"))
	var invite invitation
	if err != nil || len(data) > 8192 || json.Unmarshal(data, &invite) != nil ||
		!peer.ValidID(invite.PeerID) || invite.Token == "" || invite.PeerID == d.local.ID {
		return ProbeResult{}, errors.New("请粘贴另一台电脑的完整配对码")
	}
	candidates := invite.Addresses[:min(len(invite.Addresses), 6)]
	if invite.Relay.Valid() {
		candidates = append(candidates, peer.RelayAddr(invite.PeerID))
	}
	var result ProbeResult
	for _, raw := range candidates {
		addr := protocol.NormalizeHostAddr(raw)
		if addr == "" {
			continue
		}
		limit := 1400 * time.Millisecond
		if addr == peer.RelayAddr(invite.PeerID) {
			limit = 9 * time.Second
		}
		attempt, cancel := context.WithTimeout(ctx, limit)
		result = d.secureProbe(attempt, addr, invite.PeerID, "", invite.Token, invite.Relay)
		cancel()
		if result.AuthOK {
			info := result.Info
			d.devices.Upsert(SavedDevice{
				PeerID: info.PeerID, Hostname: info.Hostname, MAC: info.MAC, Addr: addr,
				Endpoints: info.Endpoints, Relay: invite.Relay, LastSeen: time.Now().Unix(),
			})
			return result, nil
		}
		if result.Online || ctx.Err() != nil {
			break
		}
	}
	if result.Online {
		return result, errors.New(result.ErrorHint)
	}
	return result, errors.New("暂时连不上对方。请确认双方在同一网络，或在对方电脑配置异地中继后重新复制配对码")
}

func (d *daemonController) registerPairing(mux *http.ServeMux) {
	mux.HandleFunc("/api/hub/invite", func(w http.ResponseWriter, r *http.Request) {
		snap := d.srv.Snapshot(true)
		invite := invitation{PeerID: snap.PeerID, Name: snap.Hostname, Token: d.srv.Identity().Invite()}
		for _, ep := range snap.Endpoints {
			if !snap.LANAndVPNOnly || ep.Kind != "ipv6" {
				invite.Addresses = append(invite.Addresses, ep.Addr)
			}
		}
		if !snap.LANAndVPNOnly {
			invite.Relay = snap.Relay
		}
		data, _ := json.Marshal(invite)
		writeJSON(w, map[string]string{"code": "AP1-" + base64.RawURLEncoding.EncodeToString(data)})
	})
	mux.HandleFunc("/api/hub/pair", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Code string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req) != nil {
			http.Error(w, "invalid invitation", http.StatusBadRequest)
			return
		}
		res, err := d.pairInvite(r.Context(), req.Code)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "probe": res})
	})
	mux.HandleFunc("/api/hub/revoke", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || d.srv.Revoke(req.ID) != nil {
			writeJSON(w, map[string]bool{"ok": false})
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hub/relay", func(w http.ResponseWriter, r *http.Request) {
		var cfg peer.RelayConfig
		if json.NewDecoder(r.Body).Decode(&cfg) != nil || (cfg.Address != "" && (!cfg.Valid() || len(cfg.Key) < 20)) {
			writeJSON(w, map[string]any{"ok": false, "error": "请核对中继地址、指纹和注册密钥"})
			return
		}
		if cfg.Address == "" {
			cfg = peer.RelayConfig{}
		} else if err := d.srv.Identity().CheckRelay(r.Context(), cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "中继握手失败，请核对地址、指纹和注册密钥"})
			return
		}
		if err := d.srv.ConfigStore().Update(func(c *host.Config) { c.Relay = cfg }); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		d.srv.RefreshRelay()
		writeJSON(w, map[string]bool{"ok": true})
	})
}

// Each window gets one random loopback path bound to one authorized device.
// Changing the peer's address never changes the pinned key.
type windowBridge struct {
	base      string
	target    atomic.Value
	server    *http.Server
	transport *http.Transport
}

func (d *daemonController) bridge(addr, ref string) (*windowBridge, error) {
	id := authID(ref)
	if id == "" {
		return nil, nil
	}
	saved, ok := d.savedPeer(id)
	if !ok {
		return nil, fmt.Errorf("请先配对这台电脑")
	}
	return newWindowBridge(addr, d.local.Transport(id, saved.Relay))
}

// Standalone --files and --session windows do not own the daemon. Use its
// identity read-only and keep each window's transport local to the process.
func StandaloneBridge(ctx context.Context, addr, auth string) (string, func(), error) {
	addr = normalizeHostAddr(addr)
	if addr == "" {
		return "", nil, errors.New("请输入有效的电脑地址")
	}
	local, err := peer.Open(host.IdentityDir(""))
	if err != nil {
		return "", nil, err
	}
	cli := &http.Client{Timeout: 5 * time.Second, Transport: winapi.NewDirectLANTransport()}
	defer cli.CloseIdleConnections()
	d := &daemonController{local: local, devices: LoadDeviceStore(), httpCli: cli, pingCli: cli}
	for _, dev := range d.devices.List() {
		if dev.PeerID != "" && deviceHasAddr(dev, addr) && auth == "" {
			auth = dev.auth()
			break
		}
	}
	res := d.inspectHost(ctx, addr, auth, true, "")
	if !res.AuthOK || res.Info == nil {
		if res.NeedPIN {
			return "", nil, errors.New("请核对 PIN 或重新配对")
		}
		return "", nil, fmt.Errorf("连接失败 %s", res.ErrorHint)
	}
	id := res.Info.PeerID
	if id == "" {
		return "", func() {}, nil
	}
	saved, _ := d.savedPeer(id)
	b, err := newWindowBridge(addr, local.Transport(id, saved.Relay))
	if err != nil {
		return "", nil, err
	}
	return b.base, b.Close, nil
}

func newWindowBridge(addr string, transport *http.Transport) (*windowBridge, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	prefix := "/" + rand.Text()
	b := &windowBridge{base: "http://" + ln.Addr().String() + prefix, transport: transport}
	b.target.Store(addr)
	proxy := &httputil.ReverseProxy{
		Transport: b.transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			req := p.Out
			req.URL.Host = b.target.Load().(string)
			req.URL.Scheme = "https"
			req.Host = req.URL.Host
			req.URL.Path = strings.TrimPrefix(req.URL.Path, prefix)
			req.URL.RawPath = ""
			if params := req.URL.Query(); params.Has("pin") {
				params.Del("pin")
				req.URL.RawQuery = params.Encode()
			}
			req.Header.Del("X-AirPane-PIN")
			req.Header.Del("Cookie")
		},
	}
	mux := http.NewServeMux()
	mux.Handle(prefix+"/api/", proxy)
	b.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = b.server.Serve(ln) }()
	return b, nil
}

func (b *windowBridge) Close() {
	if b != nil {
		b.server.Close()
		b.transport.CloseIdleConnections()
	}
}
