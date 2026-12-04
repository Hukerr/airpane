//go:build windows

package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"airpane/internal/protocol"
)

// SavedDevice stores a remembered/favorite LAN host PC in %APPDATA%\AirPane\devices.json.
type SavedDevice struct {
	ID            string `json:"id"`
	Alias         string `json:"alias"`
	Hostname      string `json:"hostname"`
	Addr          string `json:"addr"`
	PIN           string `json:"pin"`
	MAC           string `json:"mac,omitempty"`
	Favorite      bool   `json:"favorite"`
	GPU           string `json:"gpu,omitempty"`
	BackendLabel  string `json:"backend_label,omitempty"`
	DisplayCount  int    `json:"display_count,omitempty"`
	Version       string `json:"version,omitempty"`
	LastSeen      int64  `json:"last_seen,omitempty"`
	LastConnected int64  `json:"last_connected,omitempty"`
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

	if norm := protocol.NormalizeHostAddr(in.Addr); norm != "" {
		in.Addr = norm
	}

	// Match existing device in strict priority passes (1. ID -> 2. MAC -> 3. Hostname -> 4. normalized Addr)
	// so randomized Go map iteration can never let a stale DHCP IP overwrite an exact MAC match!
	var matchKey string
	if in.ID != "" {
		if _, ok := s.devices[in.ID]; ok {
			matchKey = in.ID
		}
	}
	inMAC := strings.ToLower(strings.TrimSpace(in.MAC))
	inHost := strings.ToLower(strings.TrimSpace(in.Hostname))
	inAddr := protocol.NormalizeHostAddr(in.Addr)

	if matchKey == "" && inMAC != "" {
		for k, ex := range s.devices {
			if strings.EqualFold(ex.MAC, inMAC) {
				matchKey = k
				break
			}
		}
	}
	if matchKey == "" && inHost != "" {
		for k, ex := range s.devices {
			if strings.EqualFold(ex.Hostname, inHost) {
				matchKey = k
				break
			}
		}
	}
	if matchKey == "" && inAddr != "" {
		for k, ex := range s.devices {
			if strings.EqualFold(protocol.NormalizeHostAddr(ex.Addr), inAddr) {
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
	if in.PIN != "" {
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
func (s *DeviceStore) Patch(id string, alias, pin, addr, mac *string, favorite *bool, hostname, gpu, backendLabel string, displayCount int) (SavedDevice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.devices[id]
	if !ok {
		return SavedDevice{}, false
	}
	if alias != nil && strings.TrimSpace(*alias) != "" {
		cur.Alias = strings.TrimSpace(*alias)
	}
	if pin != nil {
		cur.PIN = strings.TrimSpace(*pin)
	}
	if addr != nil && strings.TrimSpace(*addr) != "" {
		if norm := protocol.NormalizeHostAddr(*addr); norm != "" {
			cur.Addr = norm
		} else {
			cur.Addr = strings.TrimSpace(*addr)
		}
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
