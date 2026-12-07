package protocol

import (
	"net"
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
		{"240e:3b4:1234::5", "[240e:3b4:1234::5]:9477"},
		{"[240e:3b4:1234::5]:9477", "[240e:3b4:1234::5]:9477"},
		{"100.88.12.34", "100.88.12.34:9477"},
		{"my-pc.tail1234.ts.net", "my-pc.tail1234.ts.net:9477"},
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
		StatsStyle:     "pill",
		HardwareCursor: &bTrue,
	}
	if err := writeUIPrefsAtomic(path, in); err != nil {
		t.Fatalf("writeUIPrefsAtomic failed: %v", err)
	}
	got := loadUIPrefsLocked(path)
	if got.Theme != "light" || got.Accent != "purple" || got.DefaultProfile != "game" || got.StatsStyle != "pill" {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
	if got.HudAutoHide == nil || *got.HudAutoHide != false || got.ShowStats == nil || *got.ShowStats != true {
		t.Fatalf("bool ptr roundtrip mismatch: %+v", got)
	}

	// Unknown theme/accent/profile get sanitized back to safe defaults; "remote" profile & "bebop"/"oled" themes are preserved
	rem := UIPrefs{Theme: "bebop", Accent: "blue", DefaultProfile: "remote"}
	sanitizeUIPrefs(&rem)
	if rem.Theme != "bebop" || rem.DefaultProfile != "remote" {
		t.Fatalf("expected bebop theme and remote profile to be preserved, got %+v", rem)
	}
	oled := UIPrefs{Theme: "oled", Accent: "blue", DefaultProfile: "office"}
	sanitizeUIPrefs(&oled)
	if oled.Theme != "oled" {
		t.Fatalf("expected oled theme to be preserved, got %+v", oled)
	}

	bad := UIPrefs{Theme: "neon", Accent: "javascript:alert(1)", DefaultProfile: "ultra", StatsStyle: "giant"}
	sanitizeUIPrefs(&bad)
	if bad.Theme != "dark" || bad.Accent != "blue" || bad.DefaultProfile != "office" || bad.StatsStyle != "minimal" {
		t.Fatalf("sanitizeUIPrefs failed: %+v", bad)
	}
}

func TestClassifyHostAddrAndIPHelpers(t *testing.T) {
	if !IsCGNATIP(net.ParseIP("100.64.0.1")) || !IsCGNATIP(net.ParseIP("100.127.255.254")) {
		t.Fatalf("expected 100.64.0.0/10 to match IsCGNATIP")
	}
	if IsCGNATIP(net.ParseIP("100.63.0.1")) || IsCGNATIP(net.ParseIP("192.168.1.1")) {
		t.Fatalf("unexpected IsCGNATIP match")
	}
	if !IsTailscaleIPv6(net.ParseIP("fd7a:115c:a1e0::1234")) || IsTailscaleIPv6(net.ParseIP("240e:3b4::1")) {
		t.Fatalf("IsTailscaleIPv6 mismatch")
	}
	if !IsPublicGlobalIPv6(net.ParseIP("240e:3b4:1234::5")) {
		t.Fatalf("expected 240e:: to be public global IPv6")
	}
	for _, nonPub := range []string{"fe80::1", "fd7a:115c:a1e0::1", "fc00::1", "::1", "2001:0000:4136:e378::1", "2002:c000:0201::1", "192.168.1.1"} {
		if IsPublicGlobalIPv6(net.ParseIP(nonPub)) {
			t.Errorf("expected %s NOT to be public global IPv6", nonPub)
		}
	}

	cases := []struct {
		addr       string
		wantKind   string
		wantRemote bool
	}{
		{"192.168.50.202:9477", "lan", false},
		{"10.0.0.5:9477", "lan", false},
		{"127.0.0.1:9477", "lan", false},
		{"100.88.12.34:9477", "tailscale", true},
		{"desktop.tail1234.ts.net:9477", "tailscale", true},
		{"[fd7a:115c:a1e0::2]:9477", "tailscale", true},
		{"240e:3b4:1234::5", "ipv6", true},
		{"[240e:3b4:1234::5]:9477", "ipv6", true},
		{"1.2.3.4:9477", "wan", true},
	}
	for _, tc := range cases {
		k, _, rem := ClassifyHostAddr(tc.addr)
		if k != tc.wantKind || rem != tc.wantRemote {
			t.Errorf("ClassifyHostAddr(%q) = (%q, remote=%v), want (%q, remote=%v)", tc.addr, k, rem, tc.wantKind, tc.wantRemote)
		}
	}
}
