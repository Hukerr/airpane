//go:build windows

package hub

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"airpane/internal/peer"
	"airpane/internal/protocol"
)

// SavedDevice stores a remembered/favorite host PC in %APPDATA%\AirPane\devices.json
// along with all auto-learned LAN, Mesh VPN, and IPv6 endpoints for automatic multi-route failover.
type SavedDevice struct {
	PeerID        string                     `json:"peer_id,omitempty"`
	Relay         peer.Relay                 `json:"relay"`
	ID            string                     `json:"id"`
	Alias         string                     `json:"alias"`
	Hostname      string                     `json:"hostname"`
	Addr          string                     `json:"addr"`
	Endpoints     []protocol.NetworkEndpoint `json:"endpoints,omitempty"`
	PIN           string                     `json:"pin"`
	MAC           string                     `json:"mac,omitempty"`
	Favorite      bool                       `json:"favorite"`
	GPU           string                     `json:"gpu,omitempty"`
	BackendLabel  string                     `json:"backend_label,omitempty"`
	DisplayCount  int                        `json:"display_count,omitempty"`
	Version       string                     `json:"version,omitempty"`
	LastSeen      int64                      `json:"last_seen,omitempty"`
	LastConnected int64                      `json:"last_connected,omitempty"`
}

func endpointPriorityForKind(kind string) int {
	switch kind {
	case "lan":
		return 10
	case "tailscale":
		return 20
	case "easytier":
		return 24
	case "zerotier":
		return 28
	case "wireguard":
		return 32
	case "vpn":
		return 40
	case "ipv6":
		return 60
	case "relay":
		return 90
	default:
		return 70
	}
}

// An identity reference is public. Only the daemon holding the local
// certificate can actually authenticate a connection.
func (d SavedDevice) auth() string {
	if peer.ValidID(d.PeerID) {
		return "cert:" + d.PeerID
	}
	return d.PIN
}

func authID(ref string) string {
	id, ok := strings.CutPrefix(ref, "cert:")
	if ok && peer.ValidID(id) {
		return id
	}
	return ""
}

func makeEndpointFromAddr(rawAddr string) (protocol.NetworkEndpoint, bool) {
	norm := protocol.NormalizeHostAddr(rawAddr)
	if norm == "" {
		return protocol.NetworkEndpoint{}, false
	}
	host, _, err := net.SplitHostPort(norm)
	if err != nil {
		host = norm
	}
	kind, label, _ := protocol.ClassifyHostAddr(norm)
	return protocol.NetworkEndpoint{
		Kind:      kind,
		Label:     label,
		IP:        strings.Trim(host, "[]"),
		Addr:      norm,
		Encrypted: kind == "tailscale" || kind == "easytier" || kind == "zerotier" || kind == "wireguard" || kind == "vpn",
		Priority:  endpointPriorityForKind(kind),
	}, true
}

func identityConflicts(macA, hostA, macB, hostB string) bool {
	mA := strings.ToLower(strings.TrimSpace(macA))
	mB := strings.ToLower(strings.TrimSpace(macB))
	if mA != "" && mB != "" {
		return mA != mB
	}
	hA := strings.ToLower(strings.TrimSpace(hostA))
	hB := strings.ToLower(strings.TrimSpace(hostB))
	if hA != "" && hB != "" {
		return hA != hB
	}
	return false
}

func endpointIPFamily(ipStr, normAddr string) string {
	raw := strings.Trim(strings.TrimSpace(ipStr), "[]")
	if raw == "" && normAddr != "" {
		if h, _, err := net.SplitHostPort(normAddr); err == nil {
			raw = strings.Trim(h, "[]")
		}
	}
	if i := strings.IndexByte(raw, '%'); i >= 0 {
		raw = raw[:i]
	}
	ip := net.ParseIP(raw)
	if ip == nil {
		return ""
	}
	if ip.To4() != nil {
		return "v4"
	}
	return "v6"
}

func normalizeEndpoint(ep protocol.NetworkEndpoint) (protocol.NetworkEndpoint, bool) {
	norm := protocol.NormalizeHostAddr(ep.Addr)
	if norm == "" {
		return protocol.NetworkEndpoint{}, false
	}
	ep.Addr = norm
	if ep.IP == "" {
		if h, _, err := net.SplitHostPort(norm); err == nil {
			ep.IP = strings.Trim(h, "[]")
		}
	}
	if ep.Kind == "" || ep.Label == "" {
		k, l, _ := protocol.ClassifyHostAddr(norm)
		if ep.Kind == "" {
			ep.Kind = k
		}
		if ep.Label == "" {
			ep.Label = l
		}
	}
	if ep.Priority <= 0 {
		ep.Priority = endpointPriorityForKind(ep.Kind)
	}
	return ep, true
}

func mergeDeviceEndpoints(existing, incoming []protocol.NetworkEndpoint, primaryAddr string) []protocol.NetworkEndpoint {
	out, _ := mergeDeviceEndpointsWithPruned(existing, incoming, primaryAddr)
	return out
}

func mergeDeviceEndpointsWithPruned(existing, incoming []protocol.NetworkEndpoint, primaryAddr string) ([]protocol.NetworkEndpoint, map[string]protocol.NetworkEndpoint) {
	byAddr := make(map[string]protocol.NetworkEndpoint)
	pruned := make(map[string]protocol.NetworkEndpoint)
	add := func(ep protocol.NetworkEndpoint, overwrite bool) {
		ep, ok := normalizeEndpoint(ep)
		if !ok {
			return
		}
		key := strings.ToLower(ep.Addr)
		prev, exists := byAddr[key]
		if !exists || overwrite || (prev.Kind == "vpn" && ep.Kind != "vpn") || (prev.Label == "虚拟组网" && ep.Label != "虚拟组网") {
			if exists && ep.Interface == "" && prev.Interface != "" {
				ep.Interface = prev.Interface
			}
			byAddr[key] = ep
		}
	}

	normIncoming := make([]protocol.NetworkEndpoint, 0, len(incoming))
	incomingKeys := make(map[string]bool, len(incoming))
	replaceByKindFam := make(map[string]bool)
	replaceByIfaceFam := make(map[string]bool)
	for _, raw := range incoming {
		ep, ok := normalizeEndpoint(raw)
		if !ok {
			continue
		}
		normIncoming = append(normIncoming, ep)
		incomingKeys[strings.ToLower(ep.Addr)] = true
		fam := endpointIPFamily(ep.IP, ep.Addr)
		if fam != "" {
			// EasyTier DHCP assigns a single virtual IP per address family; drop superseded IPs so
			// recycled peer/self addresses never linger in devices.json after restarts.
			if ep.Kind == "easytier" {
				replaceByKindFam[ep.Kind+"|"+fam] = true
			}
			if iface := strings.ToLower(strings.TrimSpace(ep.Interface)); iface != "" {
				replaceByIfaceFam[iface+"|"+fam] = true
			}
		}
	}

	for _, raw := range existing {
		ep, ok := normalizeEndpoint(raw)
		if !ok {
			continue
		}
		key := strings.ToLower(ep.Addr)
		if len(normIncoming) > 0 && !incomingKeys[key] {
			fam := endpointIPFamily(ep.IP, ep.Addr)
			iface := strings.ToLower(strings.TrimSpace(ep.Interface))
			if fam != "" && (replaceByKindFam[ep.Kind+"|"+fam] || (iface != "" && replaceByIfaceFam[iface+"|"+fam])) {
				pruned[key] = ep
				continue
			}
		}
		add(ep, false)
	}
	for _, ep := range normIncoming {
		add(ep, true)
	}
	if ep, ok := makeEndpointFromAddr(primaryAddr); ok {
		if _, wasPruned := pruned[strings.ToLower(ep.Addr)]; !wasPruned {
			add(ep, false)
		}
	}
	out := make([]protocol.NetworkEndpoint, 0, len(byAddr))
	for _, ep := range byAddr {
		out = append(out, ep)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].Addr < out[j].Addr
	})
	if len(out) > 8 {
		out = out[:8]
	}
	return out, pruned
}

func deviceHasAddr(d SavedDevice, normAddr string) bool {
	if normAddr == "" {
		return false
	}
	if strings.EqualFold(protocol.NormalizeHostAddr(d.Addr), normAddr) {
		return true
	}
	for _, ep := range d.Endpoints {
		if strings.EqualFold(protocol.NormalizeHostAddr(ep.Addr), normAddr) {
			return true
		}
	}
	return false
}

// DeviceStore persists saved remote computers for instant 1-click reconnect and offline WOL.
type DeviceStore struct {
	mu      sync.RWMutex
	path    string
	devices map[string]SavedDevice
}

func defaultDevicesPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir, _ = os.UserHomeDir()
	}
	return filepath.Join(dir, "AirPane", "devices.json")
}

func LoadDeviceStore() *DeviceStore {
	p := defaultDevicesPath()
	ds := &DeviceStore{
		path:    p,
		devices: make(map[string]SavedDevice),
	}
	if data, err := os.ReadFile(p); err == nil {
		var list []SavedDevice
		if json.Unmarshal(data, &list) == nil {
			for _, d := range list {
				if norm := protocol.NormalizeHostAddr(d.Addr); norm != "" {
					d.Addr = norm
				}
				if d.ID == "" {
					d.ID = normalizeDeviceID(d)
				}
				if d.ID != "" {
					ds.devices[d.ID] = d
				}
			}
		}
	}
	return ds
}

func normalizeDeviceID(d SavedDevice) string {
	if peer.ValidID(d.PeerID) {
		return "peer:" + d.PeerID
	}
	if m := strings.ToLower(strings.TrimSpace(d.MAC)); m != "" {
		return "mac:" + m
	}
	if h := strings.ToLower(strings.TrimSpace(d.Hostname)); h != "" {
		return "host:" + h
	}
	if a := protocol.NormalizeHostAddr(d.Addr); a != "" {
		return "addr:" + a
	}
	return "addr:" + strings.ToLower(strings.TrimSpace(d.Addr))
}

func (s *DeviceStore) Get(id string) (SavedDevice, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	dev, ok := s.devices[id]
	return dev, ok
}

func (s *DeviceStore) markConnected(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dev, ok := s.devices[id]; ok {
		dev.LastConnected = time.Now().Unix()
		s.devices[id] = dev
		s.saveLocked()
	}
}

func (s *DeviceStore) List() []SavedDevice {
	s.mu.RLock()
	out := make([]SavedDevice, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, d)
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Favorite != out[j].Favorite {
			return out[i].Favorite
		}
		if out[i].LastConnected != out[j].LastConnected {
			return out[i].LastConnected > out[j].LastConnected
		}
		return out[i].LastSeen > out[j].LastSeen
	})
	return out
}

func (s *DeviceStore) Upsert(in SavedDevice) SavedDevice {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id := authID(in.PIN); id != "" {
		in.PeerID, in.PIN = id, ""
	}
	if norm := protocol.NormalizeHostAddr(in.Addr); norm != "" {
		in.Addr = norm
	}

	// Match existing device in strict priority passes (1. ID -> 2. MAC -> 3. Hostname -> 4. normalized Addr)
	// so randomized Go map iteration can never let a stale DHCP IP overwrite an exact MAC match!
	var matchKey string
	if in.PeerID != "" {
		for k, dev := range s.devices {
			if in.PeerID == dev.PeerID {
				matchKey = k
				break
			}
		}
	}
	compatible := func(dev SavedDevice) bool {
		return dev.PeerID == "" || in.PeerID == "" || dev.PeerID == in.PeerID
	}
	if matchKey == "" && in.ID != "" {
		if dev, ok := s.devices[in.ID]; ok && compatible(dev) {
			matchKey = in.ID
		}
	}
	inMAC := strings.ToLower(strings.TrimSpace(in.MAC))
	inHost := strings.ToLower(strings.TrimSpace(in.Hostname))
	inAddr := protocol.NormalizeHostAddr(in.Addr)

	if matchKey == "" && inMAC != "" {
		for k, ex := range s.devices {
			if compatible(ex) && strings.EqualFold(ex.MAC, inMAC) {
				matchKey = k
				break
			}
		}
	}
	if matchKey == "" && inHost != "" {
		for k, ex := range s.devices {
			if compatible(ex) && strings.EqualFold(ex.Hostname, inHost) && !identityConflicts(inMAC, inHost, ex.MAC, ex.Hostname) {
				matchKey = k
				break
			}
		}
	}
	if matchKey == "" && inAddr != "" {
		for k, ex := range s.devices {
			if compatible(ex) && deviceHasAddr(ex, inAddr) && !identityConflicts(inMAC, inHost, ex.MAC, ex.Hostname) {
				matchKey = k
				break
			}
		}
	}

	var cur SavedDevice
	if matchKey != "" {
		cur = s.devices[matchKey]
	} else {
		cur.ID = normalizeDeviceID(in)
		matchKey = cur.ID
	}

	if strings.TrimSpace(in.Alias) != "" {
		cur.Alias = strings.TrimSpace(in.Alias)
	}
	if strings.TrimSpace(in.Hostname) != "" {
		cur.Hostname = strings.TrimSpace(in.Hostname)
	}
	if cur.Alias == "" {
		if cur.Hostname != "" {
			cur.Alias = cur.Hostname
		} else {
			cur.Alias = in.Addr
		}
	}
	if strings.TrimSpace(in.Addr) != "" {
		cur.Addr = strings.TrimSpace(in.Addr)
	}
	if len(in.Endpoints) > 0 || cur.Addr != "" {
		merged, pruned := mergeDeviceEndpointsWithPruned(cur.Endpoints, in.Endpoints, cur.Addr)
		cur.Endpoints = merged
		if strings.TrimSpace(in.Addr) == "" && cur.Addr != "" && len(pruned) > 0 {
			curKey := strings.ToLower(protocol.NormalizeHostAddr(cur.Addr))
			if oldEP, wasPruned := pruned[curKey]; wasPruned {
				oldFam := endpointIPFamily(oldEP.IP, oldEP.Addr)
				replacement := ""
				for _, raw := range in.Endpoints {
					if ep, ok := normalizeEndpoint(raw); ok {
						if ep.Kind == oldEP.Kind && endpointIPFamily(ep.IP, ep.Addr) == oldFam {
							replacement = ep.Addr
							break
						}
						if replacement == "" {
							replacement = ep.Addr
						}
					}
				}
				if replacement != "" {
					cur.Addr = replacement
				}
			}
		}
	}
	if in.PeerID != "" {
		cur.PeerID, cur.PIN = in.PeerID, ""
		if in.Relay.Valid() {
			cur.Relay = in.Relay
		}
	} else if in.PIN != "" && cur.PeerID == "" {
		cur.PIN = in.PIN
	}
	if strings.TrimSpace(in.MAC) != "" {
		cur.MAC = strings.TrimSpace(in.MAC)
	}
	if in.Favorite {
		cur.Favorite = true
	}
	if in.GPU != "" {
		cur.GPU = in.GPU
	}
	if in.BackendLabel != "" {
		cur.BackendLabel = in.BackendLabel
	}
	if in.DisplayCount > 0 {
		cur.DisplayCount = in.DisplayCount
	}
	if in.Version != "" {
		cur.Version = in.Version
	}
	if in.LastSeen > 0 {
		cur.LastSeen = in.LastSeen
	}
	if in.LastConnected > 0 {
		cur.LastConnected = in.LastConnected
	}
	if cur.LastSeen == 0 {
		cur.LastSeen = time.Now().Unix()
	}

	s.devices[matchKey] = cur
	s.saveLocked()
	return cur
}

// Patch updates explicit user-editable fields and optional freshly probed hardware metadata.
func (s *DeviceStore) Patch(id string, alias, pin, addr, mac *string, favorite *bool, hostname, gpu, backendLabel string, displayCount int, endpoints []protocol.NetworkEndpoint, relay peer.Relay) (SavedDevice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.devices[id]
	if !ok {
		return SavedDevice{}, false
	}
	if alias != nil && strings.TrimSpace(*alias) != "" {
		cur.Alias = strings.TrimSpace(*alias)
	}
	if pin != nil && cur.PeerID == "" {
		cur.PIN = strings.TrimSpace(*pin)
		if id := authID(cur.PIN); id != "" {
			cur.PeerID, cur.PIN = id, ""
		}
	}
	if peer.ValidID(cur.PeerID) && relay.Valid() {
		cur.Relay = relay
	}
	if addr != nil && strings.TrimSpace(*addr) != "" {
		if norm := protocol.NormalizeHostAddr(*addr); norm != "" {
			cur.Addr = norm
		} else {
			cur.Addr = strings.TrimSpace(*addr)
		}
	}
	if addr != nil || len(endpoints) > 0 {
		cur.Endpoints = mergeDeviceEndpoints(cur.Endpoints, endpoints, cur.Addr)
	}
	if mac != nil {
		cur.MAC = strings.TrimSpace(*mac)
	}
	if favorite != nil {
		cur.Favorite = *favorite
	}
	if strings.TrimSpace(hostname) != "" {
		cur.Hostname = strings.TrimSpace(hostname)
	}
	if strings.TrimSpace(gpu) != "" {
		cur.GPU = strings.TrimSpace(gpu)
	}
	if strings.TrimSpace(backendLabel) != "" {
		cur.BackendLabel = strings.TrimSpace(backendLabel)
	}
	if displayCount > 0 {
		cur.DisplayCount = displayCount
	}
	s.devices[id] = cur
	s.saveLocked()
	return cur, true
}

func (s *DeviceStore) RemoveEndpoints(id string, drop map[string]bool) bool {
	if id == "" || len(drop) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.devices[id]
	if !ok {
		return false
	}
	kept := make([]protocol.NetworkEndpoint, 0, len(cur.Endpoints))
	changed := false
	for _, ep := range cur.Endpoints {
		key := strings.ToLower(protocol.NormalizeHostAddr(ep.Addr))
		if key != "" && drop[key] {
			changed = true
			continue
		}
		kept = append(kept, ep)
	}
	if !changed {
		return false
	}
	cur.Endpoints = kept
	curKey := strings.ToLower(protocol.NormalizeHostAddr(cur.Addr))
	if curKey != "" && drop[curKey] && len(kept) > 0 {
		cur.Addr = kept[0].Addr
	}
	s.devices[id] = cur
	s.saveLocked()
	return true
}

func (s *DeviceStore) Delete(id string) {
	s.mu.Lock()
	delete(s.devices, id)
	s.saveLocked()
	s.mu.Unlock()
}

func (s *DeviceStore) saveLocked() {
	list := make([]SavedDevice, 0, len(s.devices))
	for _, d := range s.devices {
		list = append(list, d)
	}
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	if b, err := json.MarshalIndent(list, "", "  "); err == nil {
		tmp := s.path + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, s.path)
		}
	}
}
