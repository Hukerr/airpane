package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAutoPresetConfig(t *testing.T) {
	for _, tt := range []struct {
		name, prior string
		auto        bool
	}{
		{"new", "", true},
		{"office", `{"profile":"office","fps":60,"bitrate_kbps":25000}`, true},
		{"game", `{"profile":"game","fps":60,"bitrate_kbps":40000}`, true},
		{"fixed", `{"profile":"game","fps":60,"bitrate_kbps":40000,"auto_preset":false}`, false},
		{"custom", `{"profile":"game","fps":90,"bitrate_kbps":16000}`, false},
		{"capped", `{"profile":"game","max_height":1080,"bitrate_kbps":40000}`, false},
		{"auto", `{"profile":"game","fps":100,"bitrate_kbps":50000,"auto_preset":true}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "client.json")
			if tt.prior != "" {
				if err := os.WriteFile(path, []byte(tt.prior), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store := loadConfigStore(path)
			cfg := store.Get()
			if cfg.AutoPreset != tt.auto {
				t.Fatalf("auto preset = %v, want %v", cfg.AutoPreset, tt.auto)
			}
			cfg.AutoPreset = !cfg.AutoPreset
			if err := store.Save(cfg); err != nil {
				t.Fatal(err)
			}
			if got := loadConfigStore(path).Get(); got != cfg {
				t.Fatalf("settings changed on reload: got %+v want %+v", got, cfg)
			}
		})
	}
}
