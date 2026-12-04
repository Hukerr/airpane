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
	"strings"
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
}

func TestBuildRelaunchScriptWaitsForOldPID(t *testing.T) {
	ps := buildRelaunchScript(`C:\Users\O'Brien\AirPane.exe`, 4242)
	if !strings.Contains(ps, "Get-Process -Id 4242") {
		t.Fatalf("expected PID wait in relaunch script, got: %s", ps)
	}
	if !strings.Contains(ps, `C:\Users\O''Brien\AirPane.exe`) {
		t.Fatalf("expected single-quote escaping in relaunch script, got: %s", ps)
	}
	if !strings.Contains(ps, "Start-Process -FilePath") {
		t.Fatalf("expected Start-Process in relaunch script, got: %s", ps)
	}
}
