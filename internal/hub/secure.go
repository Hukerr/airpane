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
	"strings"
	"sync/atomic"
	"time"

	"airpane/internal/host"
	"airpane/internal/peer"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

type invitation struct {
	PeerID    string   `json:"id"`
	Name      string   `json:"name"`
	Token     string   `json:"token"`
	Addresses []string `json:"addresses"`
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

func (d *daemonController) localName() string {
	if d.srv != nil {
		return d.srv.ConfigStore().Get().DisplayName()
	}
	return host.SavedDisplayName()
}

func (d *daemonController) secureProbe(ctx context.Context, addr, id, pin, token string) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	addr = normalizeHostAddr(addr)
	if addr == "" {
		return ProbeResult{ErrorCode: "invalid", ErrorHint: "请输入局域网地址"}
	}
	kind, label := protocol.ClassifyHostAddr(addr)
	res := ProbeResult{ActiveAddr: addr, NetworkKind: kind, NetworkLabel: label}
	if !peer.ValidID(id) || d.local == nil || d.local.ID == id {
		res.ErrorCode, res.ErrorHint = "host_mismatch", "请选择另一台电脑"
		return res
	}
	transport := d.local.Transport(id)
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
		// A broadcast alone is not permission to tell a stranger our name.
		if d.devices != nil {
			if _, known := d.savedPeer(id); known {
				req.Header.Set("X-AirPane-Device-Name", base64.RawURLEncoding.EncodeToString([]byte(d.localName())))
			}
		}
		resp, err = transport.RoundTrip(req)
	}
	if err == nil && (token != "" || (resp.StatusCode == http.StatusUnauthorized &&
		pin != "" && resp.Header.Get("X-AirPane-Pairing") != "invite")) {
		if resp != nil {
			resp.Body.Close()
		}
		name := d.localName()
		data, _ := json.Marshal(map[string]string{"name": name, "token": token})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/pair", strings.NewReader(string(data)))
		if err == nil {
			req.Header.Set("X-AirPane-PIN", pin)
			resp, err = transport.RoundTrip(req)
		}
	}
	if err != nil {
		res.ErrorCode, res.ErrorHint = classifyDialError(addr, err)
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
		if resp.Header.Get("X-AirPane-Pairing") == "invite" {
			res.NeedPIN = false
			res.ErrorCode = "invite_required"
			res.ErrorHint = "对方只接受一次性配对码，请从对方的 AirPane 复制后粘贴"
		} else if resp.StatusCode == http.StatusTooManyRequests {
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
	if d.srv != nil && d.devices != nil {
		d.devices.refreshPeerName(id, info.Hostname)
	}
	info.Endpoints = mergeDeviceEndpoints(nil, info.Endpoints, addr)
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
	var result ProbeResult
	for _, raw := range candidates {
		addr := protocol.NormalizeHostAddr(raw)
		if addr == "" {
			continue
		}
		attempt, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
		result = d.secureProbe(attempt, addr, invite.PeerID, "", invite.Token)
		cancel()
		if result.AuthOK {
			info := result.Info
			d.devices.Upsert(SavedDevice{
				PeerID: info.PeerID, Hostname: info.Hostname, MAC: info.MAC, Addr: addr,
				Endpoints: info.Endpoints, LastSeen: time.Now().Unix(),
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
	return result, errors.New("暂时连不上对方。请确认两台电脑在同一局域网，再重新复制配对码")
}

func (d *daemonController) registerPairing(mux *http.ServeMux) {
	mux.HandleFunc("/api/hub/invite", func(w http.ResponseWriter, r *http.Request) {
		endpoints := d.srv.ShareEndpoints()
		if len(endpoints) == 0 {
			writeJSON(w, map[string]string{"error": "请先在这台电脑上点「允许连接」，再复制配对码"})
			return
		}
		snap := d.srv.Snapshot(false)
		invite := invitation{PeerID: snap.PeerID, Name: snap.Hostname, Token: d.srv.Identity().Invite()}
		for _, ep := range endpoints {
			invite.Addresses = append(invite.Addresses, ep.Addr)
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
	_, ok := d.savedPeer(id)
	if !ok {
		return nil, fmt.Errorf("请先配对这台电脑")
	}
	return newWindowBridge(addr, d.local.Transport(id))
}

// A selected LAN computer or a saved certificate takes precedence over
// unauthenticated address lookup in standalone session and file windows.
func (d *daemonController) probeStandalone(ctx context.Context, addr, auth, expectedID string) ProbeResult {
	if id := authID(auth); id != "" {
		if expectedID != "" && expectedID != id {
			return ProbeResult{ErrorCode: "host_mismatch", ErrorHint: "设备身份不匹配，请重新选择电脑"}
		}
		expectedID, auth = id, ""
	}
	if expectedID == "" {
		for _, dev := range d.devices.List() {
			if dev.PeerID != "" && deviceHasAddr(dev, addr) {
				expectedID = dev.PeerID
				break
			}
		}
	}
	if expectedID != "" {
		return d.secureProbe(ctx, addr, expectedID, auth, "")
	}
	return d.inspectHost(ctx, addr, auth, true, "")
}

// StandaloneBridge returns a local URL and the verified identity for opening
// additional windows without passing the PIN on to another process.
func StandaloneBridge(ctx context.Context, addr, auth, expectedID string) (base, peerID string, closeBridge func(), err error) {
	addr = normalizeHostAddr(addr)
	if addr == "" {
		return "", "", nil, errors.New("请输入有效的电脑地址")
	}
	local, err := peer.Open(host.IdentityDir(""))
	if err != nil {
		return "", "", nil, err
	}
	cli := &http.Client{Timeout: 5 * time.Second, Transport: winapi.NewDirectLANTransport()}
	defer cli.CloseIdleConnections()
	d := &daemonController{local: local, devices: LoadDeviceStore(), httpCli: cli, pingCli: cli}
	res := d.probeStandalone(ctx, addr, auth, expectedID)
	if !res.AuthOK || res.Info == nil {
		if res.NeedPIN {
			return "", "", nil, errors.New("请核对 PIN 或重新配对")
		}
		return "", "", nil, fmt.Errorf("连接失败 %s", res.ErrorHint)
	}
	id := res.Info.PeerID
	if id == "" {
		return "", "", func() {}, nil
	}
	b, err := newWindowBridge(addr, local.Transport(id))
	if err != nil {
		return "", "", nil, err
	}
	return b.base, id, b.Close, nil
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
