//go:build windows

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		latest  string
		current string
		want    int
	}{
		{"0.2.1-beta", "0.2.0-beta", 1},
		{"0.2.0", "0.2.0-beta", 1},
		{"0.3.0-beta", "0.2.9", 1},
		{"1.0.0", "0.9.9", 1},
		{"0.2.0-beta", "0.2.0-beta", 0},
		{"0.1.0-beta", "0.2.0-beta", -1},
		{"0.2.0-beta", "0.2.0", -1},
	}
	for _, tc := range cases {
		got := CompareVersions(tc.latest, tc.current)
		if (tc.want > 0 && got <= 0) || (tc.want < 0 && got >= 0) || (tc.want == 0 && got != 0) {
			t.Fatalf("CompareVersions(%q, %q) = %d, want sign %d", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestCheckMockReleasesAndVerifyPE(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghRelease{
			{
				TagName:    "v0.9.0-beta",
				Name:       "AirPane v0.9.0-beta",
				Body:       "New update test",
				HTMLURL:    "https://github.com/Hukerr/airpane/releases/tag/v0.9.0-beta",
				Prerelease: true,
				Assets: []ghAsset{
					{
						Name:               "AirPane.exe",
						Size:               13_000_000,
						Digest:             "sha256:deadbeef",
						BrowserDownloadURL: "https://example.invalid/AirPane.exe",
					},
				},
			},
		})
	}))
	defer ts.Close()

	mgr := NewManager()
	mgr.apiURL = ts.URL
	info, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !info.HasUpdate || info.LatestVersion != "0.9.0-beta" || info.SHA256 != "deadbeef" {
		t.Fatalf("unexpected UpdateInfo: %+v", info)
	}

	// Verify PE + SHA256 validator
	tmp := filepath.Join(t.TempDir(), "fake.exe")
	buf := make([]byte, 1024*1024+16)
	buf[0], buf[1] = 'M', 'Z'
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf)
	if err := verifyPEAndHash(tmp, hex.EncodeToString(sum[:]), sum[:]); err != nil {
		t.Fatalf("verifyPEAndHash failed on valid PE: %v", err)
	}
	if err := verifyPEAndHash(tmp, "0000000000000000000000000000000000000000000000000000000000000000", sum[:]); err == nil {
		t.Fatal("expected verifyPEAndHash to fail on mismatched hash")
	}
	// Short digest must NOT panic on [:12] slice bounds!
	if err := verifyPEAndHash(tmp, "deadbeef", sum[:]); err == nil {
		t.Fatal("expected verifyPEAndHash to fail cleanly on short mismatched hash")
	}
}

func TestBuildRelaunchCommandPassesWaitPID(t *testing.T) {
	name, args := buildRelaunchCommand(`C:\Users\O'Brien\AirPane.exe`, 4242, []string{"--tray"})
	if name != `C:\Users\O'Brien\AirPane.exe` {
		t.Fatalf("unexpected exe name: %q", name)
	}
	if len(args) != 3 || args[0] != "--wait-pid" || args[1] != "4242" || args[2] != "--tray" {
		t.Fatalf("expected [--wait-pid 4242 --tray], got %v", args)
	}
	_, noArgs := buildRelaunchCommand(`C:\AirPane.exe`, 0, nil)
	if len(noArgs) != 0 {
		t.Fatalf("expected no args for pid=0, got %v", noArgs)
	}
}

func TestMatchReleaseAssetVersionedAndFallback(t *testing.T) {
	both := []ghAsset{
		{Name: "AirPane.exe", BrowserDownloadURL: "https://example.invalid/AirPane.exe"},
		{Name: "AirPane-v0.3.5-beta.exe", BrowserDownloadURL: "https://example.invalid/AirPane-v0.3.5-beta.exe"},
	}
	got := matchReleaseAsset(both, "v0.3.5-beta")
	if got == nil || got.Name != "AirPane-v0.3.5-beta.exe" {
		t.Fatalf("expected versioned asset AirPane-v0.3.5-beta.exe, got %+v", got)
	}

	legacyOnly := []ghAsset{
		{Name: "AirPane.exe", BrowserDownloadURL: "https://example.invalid/AirPane.exe"},
	}
	gotLegacy := matchReleaseAsset(legacyOnly, "v0.3.4-beta")
	if gotLegacy == nil || gotLegacy.Name != "AirPane.exe" {
		t.Fatalf("expected legacy fallback AirPane.exe, got %+v", gotLegacy)
	}

	versionedOnly := []ghAsset{
		{Name: "AirPane-v0.4.0.exe", BrowserDownloadURL: "https://example.invalid/AirPane-v0.4.0.exe"},
	}
	gotVerOnly := matchReleaseAsset(versionedOnly, "v0.4.0")
	if gotVerOnly == nil || gotVerOnly.Name != "AirPane-v0.4.0.exe" {
		t.Fatalf("expected versioned-only asset AirPane-v0.4.0.exe, got %+v", gotVerOnly)
	}
}
