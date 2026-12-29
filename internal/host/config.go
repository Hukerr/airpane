package host

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sync"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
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
	PairedOnly        bool   `json:"paired_only"`
	SharedNetwork     string `json:"shared_network,omitempty"`
	DeviceName        string `json:"device_name,omitempty"`
	NamePrompted      bool   `json:"name_prompted,omitempty"`
	ControlPrompted   bool   `json:"control_prompted,omitempty"`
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
	PairedOnly        bool   `json:"paired_only"`
	SharedNetwork     string `json:"shared_network,omitempty"`
	DeviceName        string `json:"device_name,omitempty"`
	NamePrompted      bool   `json:"name_prompted,omitempty"`
	ControlPrompted   bool   `json:"control_prompted,omitempty"`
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

// The helper needs the configured ports even before the first network grant.
// Never take ports, paths, or an interface name from the dashboard.
func SavedLANGrant() (string, winapi.LANPorts) {
	var cfg rawConfigJSON
	err := winapi.AsOrdinary(func() error {
		b, err := os.ReadFile(defaultConfigPath())
		if err != nil {
			return err
		}
		return json.Unmarshal(b, &cfg)
	})
	if err != nil || (cfg.AllowControl != nil && !*cfg.AllowControl) {
		return "", winapi.LANPorts{}
	}
	return cfg.SharedNetwork, winapi.LANPorts{TCP: cfg.Port, Discovery: cfg.DiscoverPort, Media: protocol.DefaultWebRTCUDPPort}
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
		panic(fmt.Errorf("无法安全生成本机 PIN: %w", err))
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
		Port:              protocol.DefaultHTTPPort,
		DiscoverPort:      protocol.DefaultDiscoverPort,
		PIN:               generatePIN(),
		ReceiveDir:        filepath.Join(home, "Desktop", "AirPane_Received"),
		AllowControl:      true,
		AllowPreview:      true,
		AutoPrivacyScreen: false,
		AudioEnabled:      true,
		PreventSleep:      true,
	}

	if data, err := os.ReadFile(p); err == nil {
		var loaded rawConfigJSON
		if json.Unmarshal(data, &loaded) == nil {
			cfg.PairedOnly = loaded.PairedOnly
			cfg.SharedNetwork = loaded.SharedNetwork
			cfg.DeviceName, _ = normalizeDeviceName(loaded.DeviceName)
			cfg.NamePrompted = loaded.NamePrompted || cfg.DeviceName != ""
			cfg.ControlPrompted = loaded.ControlPrompted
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

// An empty token records a decision only. A nonempty token is supplied
// solely by the local owner after a successful managed network setup.
func (s *ConfigStore) RememberControlChoice(token string) error {
	if token != "" && !winapi.ValidControlNetwork(token) {
		return winapi.ErrNetworkChanged
	}
	return s.Update(func(c *Config) {
		c.ControlPrompted = true
		if token != "" {
			c.SharedNetwork = token
		}
	})
}

func (s *ConfigStore) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeFile(s.cfg)
}

func (s *ConfigStore) writeFile(cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return winapi.WriteUserData(s.path, data)
}
