package host

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

func normalizeDeviceName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 32 {
		return "", errors.New("电脑名称最多 32 个字符")
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp) || r == '\u200B' || r == '\uFEFF' {
			return "", errors.New("电脑名称不能含换行或隐藏的控制字符")
		}
	}
	if name != "" && strings.IndexFunc(name, func(r rune) bool { return unicode.IsGraphic(r) && !unicode.IsSpace(r) }) == -1 {
		return "", errors.New("请输入可见的电脑名称")
	}
	return name, nil
}

func systemName() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "Windows PC"
}

func (cfg Config) DisplayName() string {
	if cfg.DeviceName != "" {
		return cfg.DeviceName
	}
	return systemName()
}

// A standalone viewer has no running host store. Reading the name must not
// create a host config, generate a PIN or rewrite the daemon's settings.
func SavedDisplayName() string {
	var cfg struct {
		DeviceName string `json:"device_name"`
	}
	if data, err := os.ReadFile(defaultConfigPath()); err == nil && json.Unmarshal(data, &cfg) == nil {
		if name, err := normalizeDeviceName(cfg.DeviceName); err == nil && name != "" {
			return name
		}
	}
	return systemName()
}

// Empty means follow the Windows computer name. Remember a skipped prompt too.
func (s *ConfigStore) SetDeviceName(raw string) error {
	name, err := normalizeDeviceName(raw)
	if err != nil {
		return err
	}
	return s.Update(func(c *Config) {
		c.DeviceName, c.NamePrompted = name, true
	})
}
