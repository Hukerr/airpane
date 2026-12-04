package protocol

import (
	"path/filepath"
	"testing"
)

func TestNormalizeHostAddr(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"192.168.1.10", "192.168.1.10:9477"},
		{"192.168.1.10:9480", "192.168.1.10:9480"},
		{"http://192.168.1.10/", "192.168.1.10:9477"},
		{"HTTPS://192.168.1.10:9481/api/ping?x=1#frag", "192.168.1.10:9481"},
		{"192。168。1。10：9482", "192.168.1.10:9482"},
		{"[::1]", "[::1]:9477"},
		{"[::1]:9500", "[::1]:9500"},
		{"", ""},
		{"   ", ""},
		{"192.168.1.10 bad", ""},
		{"user@192.168.1.10:9477", ""},
		{`192.168.1.10\foo`, ""},
		{"192.168.1.10:0", ""},
		{"192.168.1.10:65536", ""},
		{"192.168.1.10:abc", ""},
		{"[fe80::1", ""},
	}
	for _, tc := range cases {
		if got := NormalizeHostAddr(tc.in); got != tc.want {
			t.Errorf("NormalizeHostAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUIPrefsAtomicRoundtripAndSanitize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui_prefs.json")

	// Missing file returns sanitized defaults
	def := loadUIPrefsLocked(path)
	if def.Theme != "dark" || def.Accent != "blue" || def.DefaultProfile != "office" {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	bTrue := true
	bFalse := false
	in := UIPrefs{
		Theme:          "light",
		Accent:         "purple",
		DefaultProfile: "game",
		HudAutoHide:    &bFalse,
		ShowStats:      &bTrue,
		HardwareCursor: &bTrue,
	}
	if err := writeUIPrefsAtomic(path, in); err != nil {
		t.Fatalf("writeUIPrefsAtomic failed: %v", err)
	}
	got := loadUIPrefsLocked(path)
	if got.Theme != "light" || got.Accent != "purple" || got.DefaultProfile != "game" {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
	if got.HudAutoHide == nil || *got.HudAutoHide != false || got.ShowStats == nil || *got.ShowStats != true {
		t.Fatalf("bool ptr roundtrip mismatch: %+v", got)
	}

	// Unknown theme/accent/profile get sanitized back to safe defaults
	bad := UIPrefs{Theme: "neon", Accent: "javascript:alert(1)", DefaultProfile: "ultra"}
	sanitizeUIPrefs(&bad)
	if bad.Theme != "dark" || bad.Accent != "blue" || bad.DefaultProfile != "office" {
		t.Fatalf("sanitizeUIPrefs failed: %+v", bad)
	}
}
