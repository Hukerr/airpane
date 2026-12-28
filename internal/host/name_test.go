package host

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDeviceNameOptional(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.json")
	store := LoadConfigStore(path)
	original := store.Get()
	if original.NamePrompted || original.DisplayName() != systemName() {
		t.Fatal("a new install should offer to name the PC")
	}
	for _, tc := range []struct{ in, want string }{
		{"", ""}, {"  书房｜开发机 💻  ", "书房｜开发机 💻"}, {strings.Repeat("🔬", 32), strings.Repeat("🔬", 32)}, {"", ""},
	} {
		if err := store.SetDeviceName(tc.in); err != nil {
			t.Fatal(err)
		}
		store = LoadConfigStore(path)
		cfg := store.Get()
		if !cfg.NamePrompted || cfg.DeviceName != tc.want || cfg.PIN != original.PIN || cfg.ReceiveDir != original.ReceiveDir {
			t.Fatal("choice not persisted or unrelated settings changed")
		}
		if tc.want == "" && cfg.DisplayName() != systemName() || tc.want != "" && cfg.DisplayName() != tc.want {
			t.Fatal("wrong name advertised")
		}
	}
	for _, bad := range []string{"A\nB", "PC\x00", "foo\u202E", "\u200B", strings.Repeat("名", 33)} {
		if store.SetDeviceName(bad) == nil || store.Get().DeviceName != "" {
			t.Errorf("accepted %q", bad)
		}
	}
}
