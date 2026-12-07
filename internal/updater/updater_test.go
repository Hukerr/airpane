//go:build windows

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		latest  string
		current string
		want    int
	}{
		{"0.5.10-beta", "0.5.9-beta", 1},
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

func TestCheckFallsBackToWebFeedOnRateLimit(t *testing.T) {
	const wantSHA = "4a5ec332c96642c485e7dea6dc3c46c50595cd83449facdf427919645b5af443"
	var apiHits atomic.Int32
	var atomHits atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/releases":
			apiHits.Add(1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(5*time.Minute).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 152.175.44.171. (But here's the good news: Authenticated requests get a higher rate limit.)","documentation_url":"https://docs.github.com/rest/overview/resources-in-the-rest-api#rate-limiting"}`))
		case "/releases.atom":
			atomHits.Add(1)
			w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/nightly</id>
    <updated>2026-12-07T15:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/Hukerr/airpane/releases/tag/nightly"/>
    <title>Nightly</title>
    <content type="html">&lt;p&gt;skip me&lt;/p&gt;</content>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v0.5.8-beta</id>
    <updated>2026-12-06T12:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/Hukerr/airpane/releases/tag/v0.5.8-beta"/>
    <title>AirPane v0.5.8-beta</title>
    <content type="html">&lt;p&gt;older&lt;/p&gt;</content>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v0.9.2-beta</id>
    <updated>2026-12-07T14:14:51Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/Hukerr/airpane/releases/tag/v0.9.2-beta"/>
    <title>AirPane v0.9.2-beta</title>
    <content type="html">&lt;h2&gt;更新内容&lt;/h2&gt;&lt;ul&gt;&lt;li&gt;修复 &lt;strong&gt;403 限流&lt;/strong&gt;&lt;/li&gt;&lt;li&gt;支持 SHA-256 &amp;amp; ETag&lt;/li&gt;&lt;/ul&gt;</content>
  </entry>
</feed>`))
		case "/expanded/v0.9.2-beta":
			_, _ = fmt.Fprintf(w, `<ul>
<li class="Box-row">
  <a href="/Hukerr/airpane/releases/download/v0.9.2-beta/AirPane-v0.9.2-beta.exe">AirPane-v0.9.2-beta.exe</a>
  <span class="Truncate-text">sha256:%s</span>
  <span>19.6 MB</span>
</li>
<li class="Box-row">
  <a href="/Hukerr/airpane/releases/download/v0.9.2-beta/AirPane.exe">AirPane.exe</a>
  <span class="Truncate-text">sha256:%s</span>
  <span>19.6 MB</span>
</li>
<li class="Box-row">
  <a href="/Hukerr/airpane/archive/refs/tags/v0.9.2-beta.zip">Source code (zip)</a>
</li>
</ul>`, wantSHA, wantSHA)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewManager()
	mgr.apiURL = ts.URL + "/api/releases"
	mgr.atomURL = ts.URL + "/releases.atom"
	mgr.expandedBase = ts.URL + "/expanded"
	mgr.webBase = ts.URL

	info, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check with 403 fallback failed: %v", err)
	}
	if !info.HasUpdate || info.LatestVersion != "0.9.2-beta" || !info.IsPrerelease {
		t.Fatalf("unexpected version flags: %+v", info)
	}
	if info.AssetName != "AirPane-v0.9.2-beta.exe" || info.SHA256 != wantSHA {
		t.Fatalf("unexpected asset/sha: %+v", info)
	}
	if wantURL := ts.URL + "/Hukerr/airpane/releases/download/v0.9.2-beta/AirPane-v0.9.2-beta.exe"; info.DownloadURL != wantURL {
		t.Fatalf("DownloadURL = %q, want %q", info.DownloadURL, wantURL)
	}
	if info.AssetSize < 19*1024*1024 || info.AssetSize > 21*1024*1024 {
		t.Fatalf("unexpected approximate size: %d", info.AssetSize)
	}
	if !strings.Contains(info.ReleaseNotes, "• 修复 403 限流") || !strings.Contains(info.ReleaseNotes, "SHA-256 & ETag") {
		t.Fatalf("unexpected plain release notes: %q", info.ReleaseNotes)
	}
	if _, ok := mgr.recentUpdateInfo(time.Minute); !ok {
		t.Fatal("expected recentUpdateInfo to cache latest update for StartApply")
	}

	// Second check during rate-limit cooldown should skip api.github.com and read live atom feed.
	if _, err := mgr.Check(context.Background()); err != nil {
		t.Fatalf("second Check during cooldown failed: %v", err)
	}
	if apiHits.Load() != 1 {
		t.Fatalf("expected apiHits=1 due to rate-limit cooldown, got %d", apiHits.Load())
	}
	if atomHits.Load() != 2 {
		t.Fatalf("expected atomHits=2, got %d", atomHits.Load())
	}
}

func TestCheckWebFeedDirectHeadFallbackAndSafeHostFilter(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/releases":
			w.WriteHeader(http.StatusTooManyRequests)
		case r.URL.Path == "/releases.atom":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <link rel="alternate" href="https://github.com/Hukerr/airpane/releases/tag/v0.9.3-beta"/>
    <title>AirPane v0.9.3-beta</title>
  </entry>
</feed>`))
		case r.URL.Path == "/expanded/v0.9.3-beta":
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodHead && r.URL.Path == "/Hukerr/airpane/releases/download/v0.9.3-beta/AirPane-v0.9.3-beta.exe":
			w.Header().Set("Content-Length", "20567552")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewManager()
	mgr.apiURL = ts.URL + "/api/releases"
	mgr.atomURL = ts.URL + "/releases.atom"
	mgr.expandedBase = ts.URL + "/expanded"
	mgr.webBase = ts.URL

	info, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("expected HEAD fallback to succeed, got: %v", err)
	}
	if info.AssetName != "AirPane-v0.9.3-beta.exe" || info.AssetSize != 20567552 {
		t.Fatalf("unexpected HEAD fallback info: %+v", info)
	}

	// Ensure off-host malicious URLs are ignored while clipboard-copy fallback works without <li>.
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	htmlFrag := `<div>
		<a href="https://evil.example/Hukerr/airpane/releases/download/v1.0.0/AirPane.exe">evil</a>
		<a href="/Hukerr/airpane/releases/download/v1.0.0/AirPane-v1.0.0.exe">good</a>
		<clipboard-copy aria-label="Copy to clipboard digest for AirPane-v1.0.0.exe" value="` + digest + `"></clipboard-copy>
	</div>`
	assets := ParseExpandedAssetsHTML(htmlFrag, "https://github.com")
	if len(assets) != 1 || assets[0].Name != "AirPane-v1.0.0.exe" || assets[0].Digest != digest {
		t.Fatalf("unexpected parsed assets: %+v", assets)
	}
}

func TestCheckETag304AndConciseError(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/etag":
			n := hits.Add(1)
			if n >= 2 && r.Header.Get("If-None-Match") == `"rel-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"rel-v1"`)
			_ = json.NewEncoder(w).Encode([]ghRelease{
				{
					TagName: "v0.9.5-beta",
					Assets:  []ghAsset{{Name: "AirPane.exe", Size: 20_000_000, BrowserDownloadURL: "https://github.com/Hukerr/airpane/releases/download/v0.9.5-beta/AirPane.exe"}},
				},
			})
		case "/api/403":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 1.2.3.4. (But here's the good news: docs)","documentation_url":"https://docs.github.com"}`))
		case "/atom/502":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewManager()
	mgr.apiURL = ts.URL + "/api/etag"
	first, err := mgr.Check(context.Background())
	if err != nil || first.LatestVersion != "0.9.5-beta" {
		t.Fatalf("first Check failed: info=%+v err=%v", first, err)
	}
	second, err := mgr.Check(context.Background())
	if err != nil || second.LatestVersion != "0.9.5-beta" {
		t.Fatalf("304 Check failed: info=%+v err=%v", second, err)
	}

	mgrFail := NewManager()
	mgrFail.apiURL = ts.URL + "/api/403"
	mgrFail.atomURL = ts.URL + "/atom/502"
	mgrFail.expandedBase = ts.URL + "/expanded"
	mgrFail.webBase = ts.URL
	_, err = mgrFail.Check(context.Background())
	if err == nil {
		t.Fatal("expected error when both API and Atom fail")
	}
	if strings.Contains(err.Error(), "documentation_url") || strings.Contains(err.Error(), "good news") {
		t.Fatalf("error message leaked raw GitHub JSON: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "限流") {
		t.Fatalf("expected concise Chinese rate-limit message, got: %q", err.Error())
	}
}
