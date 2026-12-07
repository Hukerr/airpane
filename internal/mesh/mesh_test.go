//go:build windows

package mesh

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInviteCodeRoundTripAndFriendlyPaste(t *testing.T) {
	name, secret := GenerateCredentials()
	if !strings.HasPrefix(name, "ap-") || len(secret) != 12 {
		t.Fatalf("unexpected generated credentials: name=%q secret=%q", name, secret)
	}

	// Default peer pool omitted for compact invite link
	code := BuildInviteCode(Config{
		NetworkName:   name,
		NetworkSecret: secret,
		Peers:         DefaultPeers(),
	})
	if strings.Contains(code, "&p=") {
		t.Fatalf("expected default peers omitted in compact invite code, got %q", code)
	}
	gn, gs, gp, err := ParseInviteCode("这是我的口令：" + code + " 请复制到另一台电脑")
	if err != nil {
		t.Fatalf("ParseInviteCode failed: %v", err)
	}
	if gn != name || gs != secret || !isDefaultPeerList(gp) {
		t.Fatalf("roundtrip mismatch: name=%q secret=%q peers=%v", gn, gs, gp)
	}

	// Retired legacy public.easytier.top / .cn auto-migrates to active DefaultPeerNodes
	migrated := NormalizeConfig(Config{
		NetworkName:   name,
		NetworkSecret: secret,
		Peers:         []string{"tcp://public.easytier.top:11010", "udp://public.easytier.cn:11010"},
	})
	if !isDefaultPeerList(migrated.Peers) {
		t.Fatalf("expected retired default peers migrated to active pool, got %v", migrated.Peers)
	}
	if _, _, legacyPeers, err := ParseInviteCode("airpane-mesh://v1?n=ap-old&s=sec123456&p=tcp%3A%2F%2Fpublic.easytier.top%3A11010"); err != nil || !isDefaultPeerList(legacyPeers) {
		t.Fatalf("expected legacy invite peer auto-migrated, err=%v peers=%v", err, legacyPeers)
	}

	// Custom peer preserved & validated
	customCode := BuildInviteCode(Config{
		NetworkName:   "my-room",
		NetworkSecret: "s3cr3t!",
		Peers:         []string{"udp://relay.example.com:11010", "tcp://backup.example.com:11012"},
	})
	gn, gs, gp, err = ParseInviteCode(customCode)
	if err != nil || gn != "my-room" || gs != "s3cr3t!" || len(gp) != 2 {
		t.Fatalf("custom peer roundtrip failed: err=%v name=%q secret=%q peers=%v", err, gn, gs, gp)
	}

	// Friendly slash paste
	gn, gs, _, err = ParseInviteCode("ap-abc123 / pass9876")
	if err != nil || gn != "ap-abc123" || gs != "pass9876" {
		t.Fatalf("slash paste failed: err=%v name=%q secret=%q", err, gn, gs)
	}

	// Invalid / empty code rejected
	if _, _, _, err := ParseInviteCode("   "); err == nil {
		t.Fatal("expected error for empty invite code")
	}
	if _, _, _, err := ParseInviteCode("airpane-mesh://v1?n=onlyname"); err == nil {
		t.Fatal("expected error when secret is missing")
	}
}

func TestCleanPeerListAndValidation(t *testing.T) {
	peers := CleanPeerList([]string{
		"relay1.example.test:11010, udp://peer2.test:11010",
		"http://evil.invalid:80",
		"tcp://bad host with space:11010",
		"tcp://relay1.example.test:11010", // duplicate
	})
	if len(peers) != 2 || peers[0] != "tcp://relay1.example.test:11010" || peers[1] != "udp://peer2.test:11010" {
		t.Fatalf("unexpected cleaned peers: %v", peers)
	}

	if err := ValidateConfig(Config{NetworkName: "ok", NetworkSecret: "ok", CustomIPv4: "not-an-ip", Peers: peers}); err == nil {
		t.Fatal("expected error for invalid custom_ipv4")
	}
	if err := ValidateConfig(Config{NetworkName: "ok", NetworkSecret: "ok", CustomIPv4: "10.126.126.5", Peers: peers}); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
}

func TestParsePeersAndNodeOutput(t *testing.T) {
	rawPeers := []byte(`[
		{"cidr":"10.126.126.1/24","ipv4":"10.126.126.1","hostname":"CTRL-PC","cost":"Local","lat_ms":"-","loss_rate":"0.0%","tunnel_proto":"-","nat_type":"PortRestricted"},
		{"cidr":"10.126.126.2/24","ipv4":"","hostname":"DESKTOP-EMF4EP8","cost":"p2p","lat_ms":"3.4","loss_rate":"0.0%","tunnel_proto":"udp","nat_type":"Restricted"},
		{"cidr":"10.126.126.3/24","ipv4":"10.126.126.3","hostname":"OFFICE-PC","cost":"relay(1)","lat_ms":"28.1","loss_rate":"0.2%","tunnel_proto":"tcp","nat_type":"Symmetric"}
	]`)
	vip, peers := ParsePeersOutput(rawPeers)
	if vip != "10.126.126.1" {
		t.Fatalf("expected local VIP 10.126.126.1, got %q", vip)
	}
	if len(peers) != 2 {
		t.Fatalf("expected 2 remote peers, got %d (%+v)", len(peers), peers)
	}
	if peers[0].IPv4 != "10.126.126.2" || !peers[0].Direct || peers[0].ModeLabel != "点对点直连" {
		t.Fatalf("unexpected direct peer: %+v", peers[0])
	}
	if peers[1].IPv4 != "10.126.126.3" || peers[1].Direct || peers[1].ModeLabel != "公益节点中转" {
		t.Fatalf("unexpected relay peer: %+v", peers[1])
	}

	if got := ParseNodeIPv4([]byte(`{"ipv4_addr":"10.126.126.9/24","hostname":"CTRL-PC"}`)); got != "10.126.126.9" {
		t.Fatalf("expected 10.126.126.9 from ipv4_addr, got %q", got)
	}

	up, total := ParseConnectorsOutput([]byte(`[
		{"url":{"url":"tcp://a.test:11010"},"status":0},
		{"url":{"url":"tcp://b.test:11010"},"status":1},
		{"url":{"url":"tcp://c.test:11010"},"status":2},
		{"url":{"url":"tcp://d.test:11010"},"status":"CONNECTED"}
	]`))
	if up != 2 || total != 4 {
		t.Fatalf("expected 2/4 connected relays, got %d/%d", up, total)
	}
	if isSafePublicPeerURI("tcp://192.168.1.1:11010") || isSafePublicPeerURI("tcp://127.0.0.1:11010") || isSafePublicPeerURI("tcp://public.easytier.top:11010") || isSafePublicPeerURI("tcp://console.test:22020") {
		t.Fatal("unsafe/retired/console peer URI should be rejected by isSafePublicPeerURI")
	}
	if !isSafePublicPeerURI("tcp://183.230.36.171:11010") || !isSafePublicPeerURI("tcp://et.sumnight.top:11010") {
		t.Fatal("valid public peer URI should pass isSafePublicPeerURI")
	}
}

func buildTestZip(t *testing.T, dst string, files map[string][]byte) string {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestExtractEasyTierZipSafetyAndFlattening(t *testing.T) {
	tmp := t.TempDir()

	// 1. Valid archive with top-level wrapper folder
	goodZip := filepath.Join(tmp, "easytier-windows-x86_64-v2.6.4.zip")
	buildTestZip(t, goodZip, map[string][]byte{
		"easytier-windows-x86_64/easytier-core.exe": []byte("MZfake-core"),
		"easytier-windows-x86_64/easytier-cli.exe":  []byte("MZfake-cli"),
		"easytier-windows-x86_64/wintun.dll":        []byte("MZfake-wintun"),
		"easytier-windows-x86_64/Packet.dll":        []byte("MZfake-packet"),
		"easytier-windows-x86_64/ignored.ps1":       []byte("should-not-extract"),
	})
	dest := filepath.Join(tmp, "install")
	ver, err := ExtractEasyTierZip(goodZip, dest, "")
	if err != nil {
		t.Fatalf("ExtractEasyTierZip failed: %v", err)
	}
	if ver != "v2.6.4" {
		t.Fatalf("expected sniffed version v2.6.4, got %q", ver)
	}
	for _, must := range []string{"easytier-core.exe", "easytier-cli.exe", "wintun.dll", "Packet.dll"} {
		if _, err := os.Stat(filepath.Join(dest, must)); err != nil {
			t.Fatalf("expected extracted file %s: %v", must, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "ignored.ps1")); !os.IsNotExist(err) {
		t.Fatal("unexpected .ps1 extracted from archive")
	}

	// 2. Zip-Slip traversal blocked
	slipZip := filepath.Join(tmp, "evil.zip")
	buildTestZip(t, slipZip, map[string][]byte{
		"../escaped.exe":    []byte("MZbad"),
		"easytier-core.exe": []byte("MZcore"),
		"easytier-cli.exe":  []byte("MZcli"),
	})
	if _, err := ExtractEasyTierZip(slipZip, filepath.Join(tmp, "install2"), "v2.6.4"); err == nil {
		t.Fatal("expected Zip-Slip archive to be rejected")
	}

	// 3. Missing MZ PE header rejected
	badPEZip := filepath.Join(tmp, "badpe.zip")
	buildTestZip(t, badPEZip, map[string][]byte{
		"easytier-core.exe": []byte("not-a-pe"),
		"easytier-cli.exe":  []byte("not-a-pe"),
	})
	if _, err := ExtractEasyTierZip(badPEZip, filepath.Join(tmp, "install3"), "v2.6.4"); err == nil {
		t.Fatal("expected non-PE easytier-core.exe to be rejected")
	}
}

func TestBuildCoreCommandHidesSecretsFromArgs(t *testing.T) {
	spec := runtimeSpec{
		NetworkName:   "ap-secretroom",
		NetworkSecret: "super-secret-token-999",
		Hostname:      "MY-WIN-PC",
		Peers:         []string{DefaultPeerNode},
		RPCPortal:     DefaultRPCPortal,
		ListenPort:    DefaultListenPort,
		DevName:       DefaultDevName,
	}
	cmd := buildCoreCommand(`C:\dummy\easytier-core.exe`, spec)
	joinedArgs := strings.Join(cmd.Args, " ")
	if strings.Contains(joinedArgs, "super-secret-token-999") || strings.Contains(joinedArgs, "ap-secretroom") {
		t.Fatalf("credentials must NEVER appear in command line argv: %s", joinedArgs)
	}
	hasNameEnv, hasSecEnv := false, false
	for _, kv := range cmd.Env {
		if kv == "ET_NETWORK_NAME=ap-secretroom" {
			hasNameEnv = true
		}
		if kv == "ET_NETWORK_SECRET=super-secret-token-999" {
			hasSecEnv = true
		}
	}
	if !hasNameEnv || !hasSecEnv {
		t.Fatalf("expected ET_NETWORK_NAME & ET_NETWORK_SECRET in cmd.Env")
	}
	udpIdx := strings.Index(joinedArgs, "udp://0.0.0.0:")
	tcpIdx := strings.Index(joinedArgs, "tcp://0.0.0.0:")
	if udpIdx < 0 || tcpIdx < 0 || udpIdx > tcpIdx {
		t.Fatalf("expected UDP listener registered before TCP fallback, got: %s", joinedArgs)
	}
	if !strings.Contains(joinedArgs, "--default-protocol udp") {
		t.Fatalf("expected --default-protocol udp to avoid UDP-over-TCP bufferbloat, got: %s", joinedArgs)
	}

	// Default config for fresh installs must auto-reconnect once paired so users never toggle it manually.
	freshCfg := LoadConfig(filepath.Join(t.TempDir(), "missing_mesh.json"))
	if !freshCfg.AutoStart {
		t.Fatalf("expected fresh mesh config to default AutoStart=true, got %+v", freshCfg)
	}
}

func TestMatchWindowsAssetAndDownloadSHA256Verification(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "easytier-windows-x86_64-v2.6.4.zip")
	goodHash := buildTestZip(t, zipPath, map[string][]byte{
		"easytier-windows-x86_64/easytier-core.exe": []byte("MZcore-bin"),
		"easytier-windows-x86_64/easytier-cli.exe":  []byte("MZcli-bin"),
		"easytier-windows-x86_64/wintun.dll":        []byte("MZwintun"),
	})
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}

	var serveDigest string
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(ghRelease{
				TagName: "v2.6.4",
				Assets: []ghAsset{
					{Name: "easytier-gui-windows-x86_64-v2.6.4.zip", BrowserDownloadURL: ts.URL + "/wrong"},
					{Name: "easytier-windows-arm64-v2.6.4.zip", BrowserDownloadURL: ts.URL + "/wrong"},
					{
						Name:               "easytier-windows-x86_64-v2.6.4.zip",
						Size:               int64(len(zipBytes)),
						Digest:             serveDigest,
						BrowserDownloadURL: ts.URL + "/asset.zip",
					},
				},
			})
		case "/asset.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// 1. Mismatched SHA-256 fails and does NOT install
	serveDigest = "sha256:" + strings.Repeat("0", 64)
	baseBad := filepath.Join(tmp, "bad")
	mBad := NewManager(baseBad, nil, nil)
	mBad.latestURL = ts.URL + "/latest"
	mBad.listURL = ts.URL + "/none"
	mBad.metaCli = ts.Client()
	mBad.dlCli = ts.Client()
	if err := mBad.StartDownload(false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := mBad.Status(false)
		if st.Stage == "error" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if mBad.IsInstalled() || mBad.Status(false).Stage != "error" {
		t.Fatalf("expected failed SHA-256 verification, got %+v", mBad.Status(false))
	}

	// 2. Valid SHA-256 installs cleanly
	serveDigest = "sha256:" + goodHash
	baseGood := filepath.Join(tmp, "good")
	mGood := NewManager(baseGood, nil, nil)
	mGood.latestURL = ts.URL + "/latest"
	mGood.listURL = ts.URL + "/none"
	mGood.metaCli = ts.Client()
	mGood.dlCli = ts.Client()
	if err := mGood.StartDownload(false); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if mGood.IsInstalled() && mGood.Status(false).Stage == "idle" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !mGood.IsInstalled() || mGood.Status(false).Version != "v2.6.4" {
		t.Fatalf("expected clean EasyTier install v2.6.4, got %+v", mGood.Status(false))
	}
}

func TestPickAvailablePorts(t *testing.T) {
	// Occupy a loopback TCP port and verify pickAvailableRPCPortal skips it.
	lnRPC, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnRPC.Close()
	busyRPC := lnRPC.Addr().String()
	pickedRPC := pickAvailableRPCPortal(busyRPC)
	if pickedRPC == busyRPC || !isValidLoopbackAddr(pickedRPC) {
		t.Fatalf("expected alternate loopback RPC portal away from %s, got %s", busyRPC, pickedRPC)
	}

	// Occupy a wildcard TCP port and verify pickAvailableListenPort skips it.
	lnData, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnData.Close()
	busyPort := lnData.Addr().(*net.TCPAddr).Port
	pickedPort := pickAvailableListenPort(busyPort)
	if pickedPort == busyPort {
		t.Fatalf("expected alternate listen port away from busy port %d", busyPort)
	}
}

func TestFetchLatestReleaseWebFallbackOnRateLimit(t *testing.T) {
	const wantSHA = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	var redirectFail bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/latest", "/api/list":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 152.175.44.171."}`))
		case "/releases/latest":
			if redirectFail {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Location", "https://github.com/EasyTier/EasyTier/releases/tag/v2.6.4")
			w.WriteHeader(http.StatusFound)
		case "/releases.atom":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry><link rel="alternate" href="https://github.com/EasyTier/EasyTier/releases/tag/nightly"/></entry>
  <entry><link rel="alternate" href="https://github.com/EasyTier/EasyTier/releases/tag/v2.6.4"/></entry>
</feed>`))
		case "/expanded/v2.6.4":
			_, _ = w.Write([]byte(`<ul>
<li>
  <a href="/EasyTier/EasyTier/releases/download/v2.6.4/easytier-windows-x86_64-v2.6.4.zip">easytier-windows-x86_64-v2.6.4.zip</a>
  <span>sha256:` + wantSHA + `</span>
  <span>8.4 MB</span>
</li>
</ul>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewManager(t.TempDir(), nil, nil)
	mgr.latestURL = ts.URL + "/api/latest"
	mgr.listURL = ts.URL + "/api/list"
	mgr.latestWebURL = ts.URL + "/releases/latest"
	mgr.atomURL = ts.URL + "/releases.atom"
	mgr.expandedBase = ts.URL + "/expanded"
	mgr.webBase = ts.URL

	rel, asset, err := mgr.fetchLatestRelease(context.Background())
	if err != nil {
		t.Fatalf("redirect fallback failed: %v", err)
	}
	if rel.TagName != "v2.6.4" || asset.Name != "easytier-windows-x86_64-v2.6.4.zip" || parseSHA256Digest(asset.Digest) != wantSHA {
		t.Fatalf("unexpected fallback result: rel=%+v asset=%+v", rel, asset)
	}

	// Verify atom fallback skips nightly when /releases/latest fails.
	redirectFail = true
	rel2, asset2, err := mgr.fetchLatestRelease(context.Background())
	if err != nil {
		t.Fatalf("atom fallback failed: %v", err)
	}
	if rel2.TagName != "v2.6.4" || asset2.Name != "easytier-windows-x86_64-v2.6.4.zip" {
		t.Fatalf("unexpected atom fallback result: rel=%+v asset=%+v", rel2, asset2)
	}
}

func TestInviteMetaRoundTripAndPassphraseDerivation(t *testing.T) {
	cfg := Config{
		NetworkName:   "ap-test1234",
		NetworkSecret: "secret987654",
		Peers:         DefaultPeers(),
	}
	code := BuildInviteCodeWithMeta(cfg, InviteMeta{
		PIN:       "828102",
		Hostname:  "DESKTOP-HOME",
		LANAddr:   "192.168.50.26:9477",
		VirtualIP: "10.126.126.1:9477",
	})
	wrapped := "这是我的电脑连接码：" + code + "。快粘贴试试！"
	payload, err := ParseInvitePayload(wrapped)
	if err != nil {
		t.Fatalf("ParseInvitePayload failed: %v", err)
	}
	if payload.NetworkName != "ap-test1234" || payload.NetworkSecret != "secret987654" {
		t.Fatalf("unexpected credentials: %+v", payload)
	}
	if payload.PIN != "828102" || payload.Hostname != "DESKTOP-HOME" || payload.LANAddr != "192.168.50.26:9477" || payload.VirtualIP != "10.126.126.1:9477" {
		t.Fatalf("unexpected invite metadata: %+v", payload)
	}
	// Backwards-compatible ParseInviteCode must still succeed on enriched v1 codes.
	n, s, _, err := ParseInviteCode(wrapped)
	if err != nil || n != "ap-test1234" || s != "secret987654" {
		t.Fatalf("legacy ParseInviteCode failed: n=%q s=%q err=%v", n, s, err)
	}

	// Deterministic PBKDF2-SHA256 passphrase derivation.
	if _, _, err := DeriveCredentialsFromPassphrase("12345"); err == nil {
		t.Fatal("expected short passphrase (<6 runes) to be rejected")
	}
	n1, s1, err := DeriveCredentialsFromPassphrase("  home-pc-8866  ")
	if err != nil {
		t.Fatalf("DeriveCredentialsFromPassphrase failed: %v", err)
	}
	n2, s2, err := DeriveCredentialsFromPassphrase("home-pc-8866")
	if err != nil || n1 != n2 || s1 != s2 {
		t.Fatalf("expected deterministic derivation, got (%q,%q) vs (%q,%q) err=%v", n1, s1, n2, s2, err)
	}
	if !strings.HasPrefix(n1, "ap-") || len(s1) < 16 {
		t.Fatalf("unexpected derived shape: name=%q secret=%q", n1, s1)
	}
	n3, s3, err := DeriveCredentialsFromPassphrase("home-pc-8867")
	if err != nil || n1 == n3 || s1 == s3 {
		t.Fatalf("expected distinct credentials for distinct passphrases")
	}
	if err := ValidateConfig(Config{NetworkName: n1, NetworkSecret: s1, Peers: DefaultPeers()}); err != nil {
		t.Fatalf("derived config failed ValidateConfig: %v", err)
	}
}
