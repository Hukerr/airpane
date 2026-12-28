package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// ClientConfig stores last-used connection settings on the controller PC.
type ClientConfig struct {
	HostAddr       string `json:"host_addr"`
	HostMAC        string `json:"host_mac"`
	PeerID         string `json:"peer_id,omitempty"`
	FPS            int    `json:"fps"`
	BitrateKbps    int    `json:"bitrate_kbps"`
	MaxHeight      int    `json:"max_height"`
	Codec          string `json:"codec"`   // "auto" (prefer H.265), "h264"
	Profile        string `json:"profile"` // office, game, remote
	AutoPreset     bool   `json:"auto_preset"`
	HookHotkeys    bool   `json:"hook_hotkeys"`
	HardwareCursor bool   `json:"hardware_cursor"` // true = 0ms native local cursor + host draw_mouse=0 + shape sync
	AutoConnect    bool   `json:"auto_connect"`
}

type rawClientConfigJSON struct {
	HostAddr       string `json:"host_addr"`
	HostMAC        string `json:"host_mac"`
	PeerID         string `json:"peer_id"`
	FPS            int    `json:"fps"`
	BitrateKbps    int    `json:"bitrate_kbps"`
	MaxHeight      int    `json:"max_height"`
	Codec          string `json:"codec"`
	Profile        string `json:"profile"`
	AutoPreset     *bool  `json:"auto_preset"`
	HookHotkeys    *bool  `json:"hook_hotkeys"`
	HardwareCursor *bool  `json:"hardware_cursor"`
	AutoConnect    *bool  `json:"auto_connect"`
}

// LaunchOptions represents CLI parameters used when launching session or pop-out windows.
type LaunchOptions struct {
	Bridge        string
	HostAddr      string
	PIN           string
	Alias         string
	Profile       string
	DisplayID     int
	ViewOnly      bool
	PrivacyScreen bool
	Popout        bool
	Muted         bool
	AutoConn      bool
	DaemonAPIBase string `json:"-"`
	DaemonToken   string `json:"-"`
	SessionID     string `json:"-"`
}

type ConfigStore struct {
	mu   sync.RWMutex
	path string
	cfg  ClientConfig
}

func defaultClientConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir, _ = os.UserHomeDir()
	}
	return filepath.Join(dir, "AirPane", "client.json")
}

func LoadConfigStore() *ConfigStore {
	return loadConfigStore(defaultClientConfigPath())
}

func loadConfigStore(p string) *ConfigStore {
	cfg := ClientConfig{
		HostAddr:       "",
		FPS:            60,
		BitrateKbps:    25000,
		MaxHeight:      0,
		Codec:          "auto",
		Profile:        "office",
		AutoPreset:     true,
		HookHotkeys:    true,
		HardwareCursor: true,
	}
	if data, err := os.ReadFile(p); err == nil {
		var loaded rawClientConfigJSON
		if json.Unmarshal(data, &loaded) == nil {
			cfg.HostAddr = loaded.HostAddr
			cfg.HostMAC = loaded.HostMAC
			cfg.PeerID = loaded.PeerID
			if loaded.FPS > 0 {
				cfg.FPS = loaded.FPS
			}
			if loaded.BitrateKbps > 0 {
				cfg.BitrateKbps = loaded.BitrateKbps
			}
			cfg.MaxHeight = loaded.MaxHeight
			if loaded.Codec != "" {
				cfg.Codec = loaded.Codec
			}
			if loaded.Profile != "" {
				cfg.Profile = loaded.Profile
			}
			if loaded.AutoPreset != nil {
				cfg.AutoPreset = *loaded.AutoPreset
			} else {
				// Recognize only the previous native-resolution defaults.
				cfg.AutoPreset = cfg.MaxHeight == 0 && cfg.FPS == 60 &&
					((cfg.Profile == "office" && cfg.BitrateKbps == 25000) ||
						(cfg.Profile == "game" && cfg.BitrateKbps == 40000))
			}
			if loaded.HookHotkeys != nil {
				cfg.HookHotkeys = *loaded.HookHotkeys
			}
			if loaded.HardwareCursor != nil {
				cfg.HardwareCursor = *loaded.HardwareCursor
			}
			if loaded.AutoConnect != nil {
				cfg.AutoConnect = *loaded.AutoConnect
			}
		}
	}
	return &ConfigStore{path: p, cfg: cfg}
}

func (s *ConfigStore) Get() ClientConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *ConfigStore) Save(cfg ClientConfig) error {
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
