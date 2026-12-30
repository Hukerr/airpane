package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// UIPrefs stores shared cross-window UI preferences (Hub, Remote Session, Dual-Pane Files)
// in %APPDATA%\AirPane\ui_prefs.json so preferences persist across restarts even though each
// ephemeral WebView2 window serves from a random localhost port (127.0.0.1:0).
type UIPrefs struct {
	Theme          string `json:"theme"`           // "dark" | "light" | "oled" | "bebop"
	Accent         string `json:"accent"`          // "blue" | "indigo" | "purple" | "teal" | "green" | "orange" | "pink"
	DefaultProfile string `json:"default_profile"` // "office" | "game"
	HudAutoHide    *bool  `json:"hud_auto_hide,omitempty"`
	ShowStats      *bool  `json:"show_stats,omitempty"`
	StatsStyle     string `json:"stats_style,omitempty"` // "minimal" | "pill" | "card"
	HardwareCursor *bool  `json:"hardware_cursor,omitempty"`
	// Optional imported settings. After migration QuietShift owns the preference.
	AutoCheckUpdates *bool  `json:"auto_check_updates,omitempty"`
	CheckSeconds     *int64 `json:"update_check_interval_seconds,omitempty"`
	CheckHours       *int64 `json:"update_check_interval_hours,omitempty"`
}

var uiPrefsMu sync.Mutex

func defaultUIPrefsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir, _ = os.UserHomeDir()
	}
	return filepath.Join(dir, "AirPane", "ui_prefs.json")
}

func defaultUIPrefs() UIPrefs {
	return UIPrefs{
		Theme:          "dark",
		Accent:         "blue",
		DefaultProfile: "office",
	}
}

func sanitizeUIPrefs(p *UIPrefs) {
	switch p.Theme {
	case "dark", "light", "oled", "bebop":
	default:
		p.Theme = "dark"
	}
	switch p.Accent {
	case "blue", "indigo", "purple", "teal", "green", "orange", "pink":
	default:
		p.Accent = "blue"
	}
	if p.DefaultProfile != "game" && p.DefaultProfile != "remote" {
		p.DefaultProfile = "office"
	}
	switch p.StatsStyle {
	case "", "minimal", "pill", "card":
	default:
		p.StatsStyle = "minimal"
	}
}

// LoadUIPrefs reads shared UI preferences from %APPDATA%\AirPane\ui_prefs.json.
func LoadUIPrefs() UIPrefs {
	uiPrefsMu.Lock()
	defer uiPrefsMu.Unlock()
	return loadUIPrefsLocked(defaultUIPrefsPath())
}

func loadUIPrefsLocked(path string) UIPrefs {
	p := defaultUIPrefs()
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &p)
	}
	sanitizeUIPrefs(&p)
	return p
}

// PatchUIPrefs merges partial UI preference updates atomically into %APPDATA%\AirPane\ui_prefs.json.
func PatchUIPrefs(patch map[string]any) (UIPrefs, error) {
	uiPrefsMu.Lock()
	defer uiPrefsMu.Unlock()
	path := defaultUIPrefsPath()
	p := loadUIPrefsLocked(path)

	if v, ok := patch["theme"].(string); ok && strings.TrimSpace(v) != "" {
		p.Theme = strings.TrimSpace(v)
	}
	if v, ok := patch["accent"].(string); ok && strings.TrimSpace(v) != "" {
		p.Accent = strings.TrimSpace(v)
	}
	if v, ok := patch["default_profile"].(string); ok && strings.TrimSpace(v) != "" {
		p.DefaultProfile = strings.TrimSpace(v)
	}
	if v, ok := patch["hud_auto_hide"].(bool); ok {
		b := v
		p.HudAutoHide = &b
	}
	if v, ok := patch["show_stats"].(bool); ok {
		b := v
		p.ShowStats = &b
	}
	if v, ok := patch["stats_style"].(string); ok {
		p.StatsStyle = strings.TrimSpace(v)
	}
	if v, ok := patch["hardware_cursor"].(bool); ok {
		b := v
		p.HardwareCursor = &b
	}
	sanitizeUIPrefs(&p)

	if err := writeUIPrefsAtomic(path, p); err != nil {
		return p, err
	}
	return p, nil
}

func writeUIPrefsAtomic(path string, p UIPrefs) error {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
