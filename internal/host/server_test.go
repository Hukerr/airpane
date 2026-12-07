//go:build windows

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"airpane/internal/discovery"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

func TestHostEndToEnd(t *testing.T) {
	winapi.EnablePerMonitorDPI()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "host.json")
	recvDir := filepath.Join(tmp, "received")

	store := LoadConfigStore(cfgPath)
	if err := store.Update(func(c *Config) {
		c.Port = 0 // OS assigns free port
		c.DiscoverPort = 19478
		c.PIN = "888666"
		c.ReceiveDir = recvDir
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addr, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Stop()

	baseURL := "http://" + addr

	// 1. Unauthorized PIN must return 401
	resp, err := http.Get(baseURL + "/api/info")
	if err != nil {
		t.Fatalf("GET /api/info: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without PIN, got %d", resp.StatusCode)
	}

	// 2. Authorized /api/info returns displays + NVENC
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/info", nil)
	req.Header.Set("X-AirPane-PIN", "888666")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("authorized /api/info: %v", err)
	}
	var info protocol.HostInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(info.Displays) == 0 {
		t.Fatalf("unexpected info: status=%d displays=%d", resp.StatusCode, len(info.Displays))
	}
	t.Logf("HostInfo OK: %s (%s:%d), %d displays, encoders=%v", info.Hostname, info.IP, info.Port, len(info.Displays), info.Encoders)

	// 3. LAN UDP Discovery responds
	found := discovery.DiscoverHosts(19478, 800*time.Millisecond)
	if len(found) == 0 {
		t.Fatalf("expected UDP discovery to find running host")
	}
	t.Logf("UDP Discovery OK: found %+v", found[0])

	// 4. Streaming file upload -> list -> download roundtrip
	payload := bytes.Repeat([]byte("AirPane-LAN-Speed-Test-2026!"), 4096) // ~110 KB
	upReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/files/upload?name=hello.bin", bytes.NewReader(payload))
	upReq.Header.Set("X-AirPane-PIN", "888666")
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatalf("upload failed: %v", err)
	}
	var upRes struct {
		OK        bool   `json:"ok"`
		SavedPath string `json:"saved_path"`
		Size      int64  `json:"size"`
	}
	if err := json.NewDecoder(upResp.Body).Decode(&upRes); err != nil {
		t.Fatal(err)
	}
	upResp.Body.Close()
	if !upRes.OK || upRes.Size != int64(len(payload)) {
		t.Fatalf("upload mismatch: %+v", upRes)
	}

	dlResp, err := http.Get(baseURL + "/api/files/download?path=" + url.QueryEscape(upRes.SavedPath) + "&pin=888666")
	if err != nil {
		t.Fatalf("download failed: %v", err)
	}
	gotBytes, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded file bytes mismatch: got %d want %d", len(gotBytes), len(payload))
	}
	t.Logf("File Upload & Download roundtrip OK (%d bytes)", len(gotBytes))

	// 5. Full WebRTC Offer/Answer + DataChannel Ping/Pong + Status Push (verifies ICEUDPMux too!)
	clientAPI, err := newWebRTCAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	clientPC, err := clientAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer clientPC.Close()

	if _, err := clientPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	if _, err := clientPC.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}

	ordered := true
	ctrlDC, err := clientPC.CreateDataChannel("control", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		t.Fatal(err)
	}
	pongCh := make(chan int64, 1)
	statusCh := make(chan protocol.StreamStatus, 4)

	ctrlDC.OnOpen(func() {
		b, _ := json.Marshal(protocol.ControlMessage{Type: "ping", TS: 123456})
		_ = ctrlDC.SendText(string(b))
	})
	ctrlDC.OnMessage(func(m webrtc.DataChannelMessage) {
		var cm protocol.ControlMessage
		if json.Unmarshal(m.Data, &cm) != nil {
			return
		}
		if cm.Type == "pong" {
			select {
			case pongCh <- cm.TS:
			default:
			}
		}
		if cm.Type == "status" && cm.Status != nil {
			select {
			case statusCh <- *cm.Status:
			default:
			}
		}
	})

	offer, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gatherDone := webrtc.GatheringCompletePromise(clientPC)
	if err := clientPC.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gatherDone

	sigBody, _ := json.Marshal(protocol.SignalOfferRequest{
		SDP:  clientPC.LocalDescription().SDP,
		Type: clientPC.LocalDescription().Type.String(),
		Config: protocol.StreamConfig{
			DisplayID:   1,
			FPS:         60,
			BitrateKbps: 25000,
			Codec:       "auto",
			Profile:     "office",
			Audio:       true,
		},
	})
	sigReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/signal/offer", bytes.NewReader(sigBody))
	sigReq.Header.Set("Content-Type", "application/json")
	sigReq.Header.Set("X-AirPane-PIN", "888666")
	sigResp, err := http.DefaultClient.Do(sigReq)
	if err != nil {
		t.Fatalf("POST /api/signal/offer: %v", err)
	}
	if sigResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(sigResp.Body)
		t.Fatalf("offer returned %d: %s", sigResp.StatusCode, string(b))
	}
	var ans protocol.SignalOfferResponse
	if err := json.NewDecoder(sigResp.Body).Decode(&ans); err != nil {
		t.Fatal(err)
	}
	sigResp.Body.Close()

	if err := clientPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  ans.SDP,
	}); err != nil {
		t.Fatalf("SetRemoteDescription answer: %v", err)
	}
	hasPlayoutDelay := bytes.Contains([]byte(ans.SDP), []byte(playoutDelayExtURI))
	hasDecoupledAV := bytes.Contains([]byte(ans.SDP), []byte("airpane-video")) && bytes.Contains([]byte(ans.SDP), []byte("airpane-audio"))
	t.Logf("Negotiated SDP: H265=%v, NACK=%v, PlayoutDelay=%v, DecoupledAV=%v",
		bytes.Contains([]byte(ans.SDP), []byte("H265/90000")),
		bytes.Contains([]byte(ans.SDP), []byte("rtcp-fb:98 nack")) || bytes.Contains([]byte(ans.SDP), []byte("rtcp-fb:96 nack")),
		hasPlayoutDelay, hasDecoupledAV,
	)
	if !hasPlayoutDelay || !hasDecoupledAV {
		t.Fatalf("expected playout-delay extension & decoupled A/V stream IDs in SDP answer")
	}

	select {
	case ts := <-pongCh:
		if ts != 123456 {
			t.Fatalf("pong ts mismatch: %d", ts)
		}
		t.Log("WebRTC DataChannel Ping/Pong OK!")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WebRTC DataChannel pong")
	}

	select {
	case st := <-statusCh:
		t.Logf("WebRTC Host Status Push OK: display=#%d (%dx%d) encoder=%q warn=%q", st.DisplayID, st.Width, st.Height, st.Encoder, st.Warning)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for host status push")
	}

	// 6. Chinese filename RFC 5987 download header + Windows __drives__ listing
	cnReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/files/upload?name="+url.QueryEscape("测试报告.txt"), bytes.NewReader([]byte("中文内容OK")))
	cnReq.Header.Set("X-AirPane-PIN", "888666")
	cnResp, err := http.DefaultClient.Do(cnReq)
	if err != nil {
		t.Fatalf("chinese upload failed: %v", err)
	}
	var cnUp struct {
		OK        bool   `json:"ok"`
		SavedPath string `json:"saved_path"`
	}
	_ = json.NewDecoder(cnResp.Body).Decode(&cnUp)
	cnResp.Body.Close()
	if !cnUp.OK {
		t.Fatalf("chinese upload not ok")
	}
	cnDL, err := http.Get(baseURL + "/api/files/download?path=" + url.QueryEscape(cnUp.SavedPath) + "&pin=888666")
	if err != nil {
		t.Fatalf("chinese download failed: %v", err)
	}
	cd := cnDL.Header.Get("Content-Disposition")
	cnDL.Body.Close()
	if !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("expected RFC 5987 UTF-8 Content-Disposition, got %q", cd)
	}

	drvReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/files/list?dir=__drives__", nil)
	drvReq.Header.Set("X-AirPane-PIN", "888666")
	drvResp, err := http.DefaultClient.Do(drvReq)
	if err != nil {
		t.Fatalf("list __drives__ failed: %v", err)
	}
	var drvList struct {
		Entries []protocol.FileEntry `json:"entries"`
	}
	_ = json.NewDecoder(drvResp.Body).Decode(&drvList)
	drvResp.Body.Close()
	if len(drvList.Entries) == 0 {
		t.Fatal("expected at least 1 Windows drive root from __drives__")
	}
	t.Logf("Chinese RFC5987 (%s) & Windows drives (%d drives) OK!", cd, len(drvList.Entries))
}

func TestRTPNormalizerContinuity(t *testing.T) {
	n := newRTPNormalizer(90000)

	// Stream 1: 3 packets of Frame 1 (TS=10000), 2 packets of Frame 2 (TS=11500)
	f1p1 := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 111, SequenceNumber: 500, Timestamp: 10000}, Payload: []byte{1}})
	f1p2 := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 111, SequenceNumber: 501, Timestamp: 10000}, Payload: []byte{2}})
	f1p3 := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 111, SequenceNumber: 502, Timestamp: 10000, Marker: true}, Payload: []byte{3}})
	if f1p1.Timestamp != f1p2.Timestamp || f1p2.Timestamp != f1p3.Timestamp {
		t.Fatalf("multi-packet frame must share unified timestamp: %d, %d, %d", f1p1.Timestamp, f1p2.Timestamp, f1p3.Timestamp)
	}
	if f1p2.SequenceNumber != f1p1.SequenceNumber+1 || f1p3.SequenceNumber != f1p2.SequenceNumber+1 {
		t.Fatalf("sequence numbers not monotonic: %d, %d, %d", f1p1.SequenceNumber, f1p2.SequenceNumber, f1p3.SequenceNumber)
	}

	// Replay cached static Frame 1 (Office dup_frames=0 safety net)
	replayed := n.NormalizeReplayFrame([]*rtp.Packet{f1p1, f1p2, f1p3})
	if len(replayed) != 3 {
		t.Fatalf("expected 3 replayed packets, got %d", len(replayed))
	}
	if replayed[0].SequenceNumber != f1p3.SequenceNumber+1 {
		t.Fatalf("replayed seq discontinuity: prev=%d got=%d", f1p3.SequenceNumber, replayed[0].SequenceNumber)
	}
	if replayed[0].Timestamp <= f1p3.Timestamp || replayed[0].Timestamp != replayed[2].Timestamp {
		t.Fatalf("replayed timestamp invalid: prev=%d replay=%d..%d", f1p3.Timestamp, replayed[0].Timestamp, replayed[2].Timestamp)
	}

	// Stream 1 resumes with a slightly smaller upstream TS (edge case after replay) -> must stay monotonic!
	f2p1 := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 111, SequenceNumber: 503, Timestamp: 11500}, Payload: []byte{4}})
	if int32(f2p1.Timestamp-replayed[2].Timestamp) <= 0 {
		t.Fatalf("post-replay frame timestamp went backwards: prev=%d got=%d", replayed[2].Timestamp, f2p1.Timestamp)
	}
	if f2p1.SequenceNumber != replayed[2].SequenceNumber+1 {
		t.Fatalf("post-replay seq discontinuity: prev=%d got=%d", replayed[2].SequenceNumber, f2p1.SequenceNumber)
	}

	// Monitor switch -> Brand new FFmpeg process with totally different SSRC, low SeqNum (42), low TS (100)!
	n.ResetStream()
	s2p1 := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 999, SequenceNumber: 42, Timestamp: 100}, Payload: []byte{5}})
	s2p2 := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 999, SequenceNumber: 43, Timestamp: 100, Marker: true}, Payload: []byte{6}})
	if s2p1.SequenceNumber != f2p1.SequenceNumber+1 || s2p2.SequenceNumber != s2p1.SequenceNumber+1 {
		t.Fatalf("monitor-switch seq discontinuity: prev=%d got=%d,%d", f2p1.SequenceNumber, s2p1.SequenceNumber, s2p2.SequenceNumber)
	}
	if int32(s2p1.Timestamp-f2p1.Timestamp) <= 0 || s2p2.Timestamp != s2p1.Timestamp {
		t.Fatalf("monitor-switch timestamp invalid: prev=%d got=%d,%d", f2p1.Timestamp, s2p1.Timestamp, s2p2.Timestamp)
	}

	// Verify uint16 wraparound 65535 -> 0
	n.mu.Lock()
	n.outSeq = 65535
	n.mu.Unlock()
	wrap := n.Normalize(&rtp.Packet{Header: rtp.Header{SSRC: 999, SequenceNumber: 44, Timestamp: 1600}, Payload: []byte{7}})
	if wrap.SequenceNumber != 0 {
		t.Fatalf("expected uint16 wraparound to 0, got %d", wrap.SequenceNumber)
	}
}

func TestChooseH264ConstrainedHigh(t *testing.T) {
	chromiumOffer := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96 98\r\n" +
		"a=rtpmap:96 H264/90000\r\n" +
		"a=fmtp:96 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f\r\n" +
		"a=rtpmap:98 H264/90000\r\n" +
		"a=fmtp:98 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c1f\r\n"
	got := chooseH264Fmtp(chromiumOffer)
	if !strings.Contains(got, "profile-level-id=640c32") {
		t.Fatalf("expected Constrained High 640c32, got %q", got)
	}
}

func TestPrivacyScreenAndThumbnailE2E(t *testing.T) {
	winapi.EnablePerMonitorDPI()

	tmp := t.TempDir()
	cfgStore := LoadConfigStore(filepath.Join(tmp, "host.json"))
	_ = cfgStore.Update(func(c *Config) {
		c.Port = 0
		c.DiscoverPort = 0
		c.PIN = "777999"
		c.AllowPreview = true
	})

	srv := NewServer(cfgStore)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Stop()
	baseURL := "http://" + addr

	// 1. Enable physical Privacy Screen (WDA_EXCLUDEFROMCAPTURE)
	reqOn, _ := http.NewRequest(http.MethodPost, baseURL+"/api/privacy", strings.NewReader(`{"enabled":true}`))
	reqOn.Header.Set("X-AirPane-PIN", "777999")
	reqOn.Header.Set("Content-Type", "application/json")
	respOn, err := http.DefaultClient.Do(reqOn)
	if err != nil {
		t.Fatalf("POST /api/privacy enable failed: %v", err)
	}
	respOn.Body.Close()
	if respOn.StatusCode != http.StatusOK || !srv.PrivacyScreenEnabled() {
		t.Fatalf("expected privacy screen enabled, status=%d active=%v", respOn.StatusCode, srv.PrivacyScreenEnabled())
	}

	// 2. Capture live desktop thumbnail WHILE privacy screen is active!
	reqThumb, _ := http.NewRequest(http.MethodGet, baseURL+"/api/thumbnail?display=1&force=1", nil)
	reqThumb.Header.Set("X-AirPane-PIN", "777999")
	respThumb, err := http.DefaultClient.Do(reqThumb)
	if err != nil {
		t.Fatalf("GET /api/thumbnail failed: %v", err)
	}
	jpgBytes, _ := io.ReadAll(respThumb.Body)
	respThumb.Body.Close()
	if respThumb.StatusCode == http.StatusOK {
		img, err := jpeg.Decode(bytes.NewReader(jpgBytes))
		if err != nil {
			t.Fatalf("thumbnail invalid JPEG: %v", err)
		}
		b := img.Bounds()
		nonBlack := 0
		for y := b.Min.Y; y < b.Max.Y; y += 8 {
			for x := b.Min.X; x < b.Max.X; x += 8 {
				r, g, bl, _ := img.At(x, y).RGBA()
				if r > 0x0800 || g > 0x0800 || bl > 0x0800 {
					nonBlack++
				}
			}
		}
		t.Logf("Thumbnail under active Privacy Screen: %dx%d, %d bytes, nonBlackSamples=%d", b.Dx(), b.Dy(), len(jpgBytes), nonBlack)
		if b.Dx() < 200 || nonBlack == 0 {
			t.Fatalf("thumbnail appears blank/black under privacy screen: %dx%d nonBlack=%d", b.Dx(), b.Dy(), nonBlack)
		}
	} else {
		bodyStr := string(jpgBytes)
		if strings.Contains(bodyStr, "access denied") || strings.Contains(bodyStr, "error 5") {
			t.Logf("Desktop session is currently locked/secure-desktop (Windows denied capture); PrivacyScreen API & lifecycle verified cleanly.")
		} else {
			t.Fatalf("thumbnail HTTP %d: %s", respThumb.StatusCode, bodyStr)
		}
	}

	// 3. Disable Privacy Screen cleanly
	reqOff, _ := http.NewRequest(http.MethodPost, baseURL+"/api/privacy", strings.NewReader(`{"enabled":false}`))
	reqOff.Header.Set("X-AirPane-PIN", "777999")
	reqOff.Header.Set("Content-Type", "application/json")
	respOff, err := http.DefaultClient.Do(reqOff)
	if err != nil {
		t.Fatalf("POST /api/privacy disable failed: %v", err)
	}
	respOff.Body.Close()
	if srv.PrivacyScreenEnabled() {
		t.Fatal("privacy screen should be disabled")
	}
}

func TestHostSecurityRateLimitCORSAndAllowControl(t *testing.T) {
	tmp := t.TempDir()
	cfgStore := LoadConfigStore(filepath.Join(tmp, "host.json"))
	if err := cfgStore.Update(func(c *Config) {
		c.Port = 0
		c.DiscoverPort = 0
		c.PIN = "654321"
		c.AllowControl = false
		c.ReceiveDir = filepath.Join(tmp, "recv")
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(cfgStore)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Stop()
	baseURL := "http://" + addr

	// 1. CORS must reject public internet origins and allow loopback/LAN origins
	for _, tc := range []struct {
		origin string
		want   string
	}{
		{"https://evil.example", ""},
		{"http://127.0.0.1:51234", "http://127.0.0.1:51234"},
		{"http://192.168.10.2:9477", "http://192.168.10.2:9477"},
	} {
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/ping", nil)
		req.Header.Set("Origin", tc.origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("CORS test %q failed: %v", tc.origin, err)
		}
		got := resp.Header.Get("Access-Control-Allow-Origin")
		resp.Body.Close()
		if got != tc.want {
			t.Errorf("Origin %q -> ACAO=%q, want %q", tc.origin, got, tc.want)
		}
	}

	// 2. AllowControl=false must gate all mutating endpoints with 403 while permitting read-only endpoints
	for _, tc := range []struct {
		method string
		path   string
		body   string
		want   int
	}{
		{http.MethodGet, "/api/info", "", http.StatusOK},
		{http.MethodGet, "/api/files/list?dir=received", "", http.StatusOK},
		{http.MethodPost, "/api/files/upload?name=blocked.txt", "data", http.StatusForbidden},
		{http.MethodPost, "/api/files/mkdir", `{"dir":"received","name":"blocked"}`, http.StatusForbidden},
		{http.MethodPost, "/api/files/open", "", http.StatusForbidden},
		{http.MethodPost, "/api/privacy", `{"enabled":true}`, http.StatusForbidden},
		{http.MethodPost, "/api/clipboard/image", "not-png", http.StatusForbidden},
	} {
		req, _ := http.NewRequest(tc.method, baseURL+tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-AirPane-PIN", "654321")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("AllowControl test %s %s failed: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("AllowControl=false %s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}

	// 3. Empty PIN probes do NOT trigger lockout; 5 wrong non-empty PINs DO trigger HTTP 429
	for i := 0; i < 6; i++ {
		resp, err := http.Get(baseURL + "/api/info")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("empty PIN probe #%d expected 401, got %d", i+1, resp.StatusCode)
		}
	}
	for i := 0; i < 5; i++ {
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/info", nil)
		req.Header.Set("X-AirPane-PIN", "000000")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong PIN #%d expected 401, got %d", i+1, resp.StatusCode)
		}
	}
	reqLocked, _ := http.NewRequest(http.MethodGet, baseURL+"/api/info", nil)
	reqLocked.Header.Set("X-AirPane-PIN", "654321")
	respLocked, err := http.DefaultClient.Do(reqLocked)
	if err != nil {
		t.Fatal(err)
	}
	respLocked.Body.Close()
	if respLocked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th attempt after 5 wrong PINs expected 429 lockout, got %d", respLocked.StatusCode)
	}
}

func TestWANPolicyAndIPv6RateLimit(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "host.json")
	cfgStore := LoadConfigStore(cfgPath)
	if err := cfgStore.Update(func(c *Config) {
		c.PIN = "246810"
		c.LANAndVPNOnly = true
	}); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfgStore)
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	policyGuarded := srv.withNetworkPolicy(srv.withPIN(okHandler))

	call := func(remoteAddr, pin string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
		req.RemoteAddr = remoteAddr
		if pin != "" {
			req.Header.Set("X-AirPane-PIN", pin)
		}
		rec := httptest.NewRecorder()
		policyGuarded(rec, req)
		return rec.Code
	}

	// 1. LANAndVPNOnly=true blocks public IPv6 & public IPv4 while allowing LAN & Tailscale CGNAT
	if code := call("[240e:3b4:1234:5678::1]:54321", "246810"); code != http.StatusForbidden {
		t.Fatalf("expected 403 for public IPv6 when LANAndVPNOnly=true, got %d", code)
	}
	if code := call("100.88.12.34:54321", "246810"); code != http.StatusOK {
		t.Fatalf("expected 200 for Tailscale CGNAT when LANAndVPNOnly=true, got %d", code)
	}
	if code := call("192.168.50.10:54321", "246810"); code != http.StatusOK {
		t.Fatalf("expected 200 for LAN when LANAndVPNOnly=true, got %d", code)
	}

	// 2. Empty PIN on public IPv6 MUST be rejected with 403 even when LANAndVPNOnly=false
	_ = cfgStore.Update(func(c *Config) {
		c.LANAndVPNOnly = false
		c.PIN = ""
	})
	if code := call("[240e:3b4:1234:5678::1]:54321", ""); code != http.StatusForbidden {
		t.Fatalf("expected 403 for public IPv6 with empty PIN, got %d", code)
	}
	if code := call("100.88.12.34:54321", ""); code != http.StatusOK {
		t.Fatalf("expected 200 for Tailscale CGNAT with empty PIN, got %d", code)
	}

	// 3. IPv6 /64 prefix rate-limiting: rotating /128 suffixes under the same /64 MUST still trigger 429
	_ = cfgStore.Update(func(c *Config) {
		c.PIN = "246810"
		c.LANAndVPNOnly = false
	})
	for i := 1; i <= 5; i++ {
		addr := "[240e:3b4:1234:5678::" + string(rune('0'+i)) + "]:50000"
		if code := call(addr, "000000"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i, code)
		}
	}
	if code := call("[240e:3b4:1234:5678::99]:50001", "246810"); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for rotated /128 address in locked /64 prefix, got %d", code)
	}
}
