package host

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sync"

	"airpane/internal/peer"
	"airpane/internal/protocol"
)

// Config holds persisted host settings stored under %APPDATA%\AirPane\host.json.
type Config struct {
	Port              int    `json:"port"`
	DiscoverPort      int    `json:"discover_port"`
	PIN               string `json:"pin"`
	ReceiveDir        string `json:"receive_dir"`
	AllowControl      bool   `json:"allow_control"`
	AllowPreview      bool   `json:"allow_preview"`
	AutoPrivacyScreen bool   `json:"auto_privacy_screen"`
	AudioEnabled      bool   `json:"audio_enabled"`
	PreventSleep      bool   `json:"prevent_sleep"`
	LANAndVPNOnly     bool   `json:"lan_and_vpn_only"`
	Relay             peer.RelayConfig `json:"relay"`
	PairedOnly        bool `json:"paired_only"`
}

type rawConfigJSON struct {
	Port              int    `json:"port"`
	DiscoverPort      int    `json:"discover_port"`
	PIN               string `json:"pin"`
	ReceiveDir        string `json:"receive_dir"`
	AllowControl      *bool  `json:"allow_control"`
	AllowPreview      *bool  `json:"allow_preview"`
	AutoPrivacyScreen *bool  `json:"auto_privacy_screen"`
	AudioEnabled      *bool  `json:"audio_enabled"`
	PreventSleep      *bool  `json:"prevent_sleep"`
	LANAndVPNOnly     *bool  `json:"lan_and_vpn_only"`
	Relay             peer.RelayConfig `json:"relay"`
	PairedOnly        bool `json:"paired_only"`
}

type ConfigStore struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

func defaultConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir, _ = os.UserHomeDir()
	}
	return filepath.Join(dir, "AirPane", "host.json")
}

func IdentityDir(configPath string) string {
	if configPath == "" {
		configPath = defaultConfigPath()
	}
	return configPath + ".identity"
}

func generatePIN() string {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return "246810"
	}
	return fmt.Sprintf("%06d", n.Int64()+100000)
}

func LoadConfigStore(customPath string) *ConfigStore {
	p := customPath
	if p == "" {
		p = defaultConfigPath()
	}
	home, _ := os.UserHomeDir()
	cfg := Config{
		Port:         protocol.DefaultHTTPPort,
		DiscoverPort: protocol.DefaultDiscoverPort,
		PIN:          generatePIN(),
		ReceiveDir:   filepath.Join(home, "Desktop", "AirPane_Received"),
		AllowControl:      true,
		AllowPreview:      true,
		AutoPrivacyScreen: false,
		AudioEnabled:      true,
		PreventSleep:      true,
	}

	if data, err := os.ReadFile(p); err == nil {
		var loaded rawConfigJSON
		if json.Unmarshal(data, &loaded) == nil {
			cfg.Relay = loaded.Relay
			cfg.PairedOnly = loaded.PairedOnly
			if loaded.Port > 0 {
				cfg.Port = loaded.Port
			}
			if loaded.DiscoverPort > 0 {
				cfg.DiscoverPort = loaded.DiscoverPort
			}
			if loaded.PIN != "" {
				cfg.PIN = loaded.PIN
			}
			if loaded.ReceiveDir != "" {
				cfg.ReceiveDir = loaded.ReceiveDir
			}
			if loaded.AllowControl != nil {
				cfg.AllowControl = *loaded.AllowControl
			}
			if loaded.AllowPreview != nil {
				cfg.AllowPreview = *loaded.AllowPreview
			}
			if loaded.AutoPrivacyScreen != nil {
				cfg.AutoPrivacyScreen = *loaded.AutoPrivacyScreen
			}
			if loaded.AudioEnabled != nil {
				cfg.AudioEnabled = *loaded.AudioEnabled
			}
			if loaded.PreventSleep != nil {
				cfg.PreventSleep = *loaded.PreventSleep
			}
			if loaded.LANAndVPNOnly != nil {
				cfg.LANAndVPNOnly = *loaded.LANAndVPNOnly
			}
		}
	}

	cs := &ConfigStore{path: p, cfg: cfg}
	_ = cs.Save()
	return cs
}

func (s *ConfigStore) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *ConfigStore) Update(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	fn(&next)
	if err := s.writeFile(next); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

func (s *ConfigStore) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeFile(s.cfg)
}

func (s *ConfigStore) writeFile(cfg Config) error {
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
