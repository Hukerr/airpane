//go:build windows

package host

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"airpane/internal/capture"
	"airpane/internal/discovery"
	"airpane/internal/lan"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

const (
	binOpMouseAbs = 0x01 // [0x01, ux_u16_be, uy_u16_be] -> 5 bytes
	binOpMouseRel = 0x02 // [0x02, dx_i16_be, dy_i16_be] -> 5 bytes
	binOpPing     = 0x03 // [0x03, ts_f64_be] -> 9 bytes unordered RTT probe (no SCTP HOL blocking)

	playoutDelayExtURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"
)

// Static 3-byte RFC 5285 playout-delay payload (min=0ms, max=0ms) to avoid per-packet slice allocs.
var zeroPlayoutDelayPayload = []byte{0x00, 0x00, 0x00}

// rtpNormalizer guarantees strictly monotonic RTP SequenceNumbers and continuous
// wall-clock-bridged Timestamps across FFmpeg restarts, monitor switches, profile toggles,
// pause/resume cycles, and static-frame replays — preventing SRTP ROC desync, NACK ring
// corruption, and browser jitter-buffer freezes.
type rtpNormalizer struct {
	mu            sync.Mutex
	clockRate     uint32
	started       bool
	outSeq        uint16
	outBaseTS     uint32
	lastOutTS     uint32
	curFrameOutTS uint32
	lastEmitAt    time.Time

	srcHasStream bool
	srcSSRC      uint32
	srcBaseTS    uint32
	prevSrcTS    uint32
}

func newRTPNormalizer(clockRate uint32) *rtpNormalizer {
	return &rtpNormalizer{clockRate: clockRate}
}

func (n *rtpNormalizer) ResetStream() {
	n.mu.Lock()
	n.srcHasStream = false
	n.mu.Unlock()
}

func (n *rtpNormalizer) Normalize(in *rtp.Packet) *rtp.Packet {
	p := in.Clone()
	n.NormalizeInPlace(p)
	return p
}

// NormalizeInPlace rewrites SequenceNumber and Timestamp directly on p with zero heap
// allocations. Safe whenever the caller owns p exclusively and downstream WriteRTP consumes
// p synchronously (verified for pion/webrtc TrackLocalStaticRTP + NACK ResponderInterceptor).
func (n *rtpNormalizer) NormalizeInPlace(p *rtp.Packet) {
	n.mu.Lock()
	n.normalizeInPlace(p)
	n.mu.Unlock()
}

// NormalizeInPlaceOwned is the zero-lock video hot path. The caller must serialize
// it with the normalizer's ResetStream and ReplayFrame operations.
func (n *rtpNormalizer) NormalizeInPlaceOwned(p *rtp.Packet) {
	n.normalizeInPlace(p)
}

func (n *rtpNormalizer) normalizeInPlace(p *rtp.Packet) {
	if !n.started {
		now := time.Now()
		n.started = true
		n.outSeq = 1000
		n.outBaseTS = p.Timestamp
		n.lastOutTS = p.Timestamp
		n.curFrameOutTS = p.Timestamp
		n.lastEmitAt = now
		n.srcHasStream = true
		n.srcSSRC = p.SSRC
		n.srcBaseTS = p.Timestamp
		n.prevSrcTS = p.Timestamp
		p.SequenceNumber = n.outSeq
		return
	}

	minStep := max(n.clockRate/120, 1) // ~8.3ms minimum step between distinct streams/frames
	maxStep := n.clockRate * 30        // cap long-pause timestamp step to 30s

	if !n.srcHasStream || p.SSRC != n.srcSSRC {
		now := time.Now()
		elapsed := uint32(max(0, now.Sub(n.lastEmitAt).Seconds()) * float64(n.clockRate))
		if elapsed < minStep {
			elapsed = minStep
		} else if elapsed > maxStep {
			elapsed = maxStep
		}
		n.outBaseTS = n.lastOutTS + elapsed
		n.srcSSRC = p.SSRC
		n.srcBaseTS = p.Timestamp
		n.prevSrcTS = p.Timestamp
		n.srcHasStream = true
		n.curFrameOutTS = n.outBaseTS
		n.lastOutTS = n.curFrameOutTS
		n.lastEmitAt = now
		n.outSeq++
		p.SequenceNumber = n.outSeq
		p.Timestamp = n.curFrameOutTS
		return
	}

	if p.Timestamp == n.prevSrcTS {
		// All packets in one frame share the timestamp. The first packet already recorded
		// the wall clock sample, so avoid another time.Now() for every RTP fragment.
		n.outSeq++
		p.SequenceNumber = n.outSeq
		p.Timestamp = n.curFrameOutTS
		return
	}

	// New frame from the same upstream FFmpeg process
	now := time.Now()
	relTS := p.Timestamp - n.srcBaseTS
	outTS := n.outBaseTS + relTS
	if int32(outTS-n.lastOutTS) <= 0 {
		// Replayed static frame advanced lastOutTS slightly ahead; shift anchor forward seamlessly
		bump := (n.lastOutTS - outTS) + minStep
		n.outBaseTS += bump
		outTS = n.lastOutTS + minStep
	}

	n.prevSrcTS = p.Timestamp
	n.curFrameOutTS = outTS
	n.lastOutTS = outTS
	n.lastEmitAt = now
	n.outSeq++
	p.SequenceNumber = n.outSeq
	p.Timestamp = outTS
}

// ReplayFrame assigns fresh RTP headers and streams the immutable cached
// payloads to a synchronous writer. The writer must consume p before returning.
// Session.writeMu serializes the whole frame with live video and restarts.
func (n *rtpNormalizer) ReplayFrame(pkts []*rtp.Packet, write func(p *rtp.Packet)) {
	if len(pkts) == 0 {
		return
	}
	now := time.Now()

	n.mu.Lock()

	step := uint32(max(0, now.Sub(n.lastEmitAt).Seconds()) * float64(n.clockRate))
	minStep := max(n.clockRate/60, 1)
	maxStep := n.clockRate * 30
	if step < minStep {
		step = minStep
	} else if step > maxStep {
		step = maxStep
	}
	ts := n.lastOutTS + step
	seq := n.outSeq
	n.outSeq += uint16(len(pkts))
	n.curFrameOutTS = ts
	n.lastOutTS = ts
	n.lastEmitAt = now
	n.mu.Unlock()

	var p rtp.Packet
	for _, src := range pkts {
		seq++
		p = *src
		// Header extensions may be modified to set playout delay.
		if len(src.Extensions) != 0 || len(src.CSRC) != 0 {
			p.Header = src.Header.Clone()
		}
		p.SequenceNumber = seq
		p.Timestamp = ts
		write(&p)
	}
}

// SessionSnapshot is shown in the host dashboard UI.
type SessionSnapshot struct {
	ID          string `json:"id"`
	RemoteAddr  string `json:"remote_addr"`
	DisplayID   int    `json:"display_id"`
	DisplayName string `json:"display_name"`
	Encoder     string `json:"encoder"`
	AudioActive bool   `json:"audio_active"`
	ConnectedAt int64  `json:"connected_at"`
}

// Session manages a single WebRTC peer connection (one client window) on the host.
type Session struct {
	peerID       string
	networkToken string
	ID           string
	RemoteAddr   string
	ConnectedAt  time.Time

	server            *Server
	pc                *webrtc.PeerConnection
	videoTrk          *webrtc.TrackLocalStaticRTP
	audioTrk          *webrtc.TrackLocalStaticRTP
	videoNorm         *rtpNormalizer
	audioNorm         *rtpNormalizer
	videoPacer        *rtpBurstPacer
	releaseHiResTimer func()
	playoutDelayExtID uint8
	playoutDelayExts  []rtp.Extension // pre-built immutable 1-element slice for 0-alloc RTP hot path
	injector          *winapi.InputInjector

	mu                 sync.Mutex
	videoMu            sync.Mutex
	writeMu            sync.Mutex // serialize live frames, cached replay and stream resets
	audioMu            sync.Mutex
	cancelCursor       context.CancelFunc
	connectionTimer    *time.Timer
	ctx                context.Context
	cancel             context.CancelFunc
	controlDC          *webrtc.DataChannel
	lastDesktopRequest time.Time
	cfg                protocol.StreamConfig
	display            protocol.DisplayInfo
	videoPipe          *capture.VideoPipeline
	pipeGen            uint64
	frameCount         uint64
	initFramePkts      []*rtp.Packet
	initFrameTruncated bool
	initFrameDone      bool
	lastFrameAt        time.Time
	lastReplayAt       time.Time
	lastRestartAt      time.Time
	status             protocol.StreamStatus
	audioSubbed        bool
	paused             bool
	closed             bool
}

func (s *Session) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func newWebRTCAPI(udpMux ice.UDPMux) (*webrtc.API, error) {
	return webRTCForLAN(udpMux, lan.Snapshot(), true)
}

func webRTCForLAN(udpMux ice.UDPMux, nets lan.Networks, includeLoopback bool) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}

	videoFB := []webrtc.RTCPFeedback{
		{Type: "goog-remb"},
		{Type: "transport-cc"},
		{Type: "ccm", Parameter: "fir"},
		{Type: "nack"},
		{Type: "nack", Parameter: "pli"},
	}

	// Register H.265 (HEVC) for ultra-sharp low-bitrate streaming on supported GPUs/WebView2
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeH265,
			ClockRate:    90000,
			RTCPFeedback: videoFB,
		},
		PayloadType: 98,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}

	// Register H.264 Constrained High (Chromium's preferred zero-B-frame High), High, Main, Constrained Baseline, Baseline
	h264Profiles := []struct {
		pt   webrtc.PayloadType
		fmtp string
	}{
		{104, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c32"},
		{96, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640032"},
		{97, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d0032"},
		{102, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		{103, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f"},
	}
	for _, p := range h264Profiles {
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    90000,
				SDPFmtpLine:  p.fmtp,
				RTCPFeedback: videoFB,
			},
			PayloadType: p.pt,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}

	// Register Opus stereo 48kHz low-delay audio
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   48000,
			Channels:    2,
			SDPFmtpLine: "minptime=10;useinbandfec=1",
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}

	// Register playout-delay RTP header extension so Chromium enters its 0ms interactive render path!
	_ = m.RegisterHeaderExtension(
		webrtc.RTPHeaderExtensionCapability{URI: playoutDelayExtURI},
		webrtc.RTPCodecTypeVideo,
	)

	// Register default interceptors: NACK retransmission, RTCP SR/RR, TWCC (crucial for Wi-Fi!)
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		return nil, err
	}

	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(includeLoopback)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	// Apply the same policy to ICE as to the signalling connection.
	local := func(ip net.IP) bool {
		if ip.IsLoopback() {
			return includeLoopback
		}
		return localCandidate(nets, ip)
	}
	se.SetIPFilter(local)
	se.SetRemoteIPFilter(func(ip net.IP) bool {
		if ip.IsLoopback() {
			return includeLoopback
		}
		return nets.Contains(ip)
	})
	se.SetHostAcceptanceMinWait(0)
	se.SetSRTPReplayProtectionWindow(2048)
	if udpMux != nil {
		se.SetICEUDPMux(scopedMux{udpMux, local})
	}
	se.SetInterfaceFilter(func(iface string) bool {
		return !discovery.IsVirtualAdapter(iface)
	})

	return webrtc.NewAPI(
		webrtc.WithMediaEngine(m),
		webrtc.WithInterceptorRegistry(ir),
		webrtc.WithSettingEngine(se),
	), nil
}

func chooseVideoCodec(offerSDP string, requested string, caps capture.Capabilities) string {
	sdpHasH265 := strings.Contains(strings.ToUpper(offerSDP), "H265/90000")
	reqLow := strings.ToLower(strings.TrimSpace(requested))
	if (reqLow == "h265" || reqLow == "hevc" || reqLow == "" || reqLow == "auto") && sdpHasH265 && caps.HasHEVC {
		return "h265"
	}
	return "h264"
}

// clampStreamConfig enforces real physical monitor refresh rate & verified hardware encoder limits
// so impossible settings (e.g. 90fps on a 60Hz monitor or 100Mbps on CPU x264) never cause grey/frozen frames.
func clampStreamConfig(disp protocol.DisplayInfo, cfg *protocol.StreamConfig, caps capture.Capabilities) string {
	maxFPS, maxBR := caps.EffectiveLimits(disp)
	var notes []string
	if cfg.FPS <= 0 {
		cfg.FPS = min(60, maxFPS)
	}
	if cfg.FPS > maxFPS {
		notes = append(notes, fmt.Sprintf("帧率已按当前屏(%dHz/%s)自动限幅为 %d FPS", max(disp.RefreshRate, 60), caps.ToProtocol().BackendLabel, maxFPS))
		cfg.FPS = maxFPS
	}
	if cfg.BitrateKbps <= 0 {
		cfg.BitrateKbps = min(25000, maxBR)
	}
	if cfg.BitrateKbps > maxBR {
		notes = append(notes, fmt.Sprintf("码率已按编码器上限自动适配为 %dM", maxBR/1000))
		cfg.BitrateKbps = maxBR
	}
	return strings.Join(notes, "；")
}

func chooseH264Fmtp(offerSDP string) string {
	lines := strings.Split(strings.ToLower(offerSDP), "\n")
	cands := []struct {
		needle string
		fmtp   string
	}{
		{"profile-level-id=640c", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c32"},
		{"profile-level-id=6400", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640032"},
		{"profile-level-id=4d00", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d0032"},
		{"profile-level-id=42e0", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		{"profile-level-id=4200", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f"},
	}
	for _, cand := range cands {
		for _, ln := range lines {
			if strings.HasPrefix(ln, "a=fmtp:") &&
				strings.Contains(ln, "packetization-mode=1") &&
				strings.Contains(ln, cand.needle) {
				return cand.fmtp
			}
		}
	}
	return ""
}

func drainRTCP(sender *webrtc.RTPSender) {
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
}

func readVideoRTCP(sender *webrtc.RTPSender, onPLI func()) {
	go func() {
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			for _, pkt := range pkts {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					if onPLI != nil {
						onPLI()
					}
				}
			}
		}
	}()
}

func (srv *Server) createSession(remoteAddr string, req protocol.SignalOfferRequest, network winapi.LANProfile) (*Session, protocol.SignalOfferResponse, error) {
	displays, err := srv.getDisplaysCached(true)
	if err != nil || len(displays) == 0 {
		return nil, protocol.SignalOfferResponse{}, fmt.Errorf("未检测到可用显示器: %v", err)
	}

	selected := displays[0]
	for _, d := range displays {
		if d.ID == req.Config.DisplayID {
			selected = d
			break
		}
	}
	caps := capture.DetectCapabilities()
	cfg := req.Config
	cfg.DisplayID = selected.ID
	if cfg.Profile != "game" && cfg.Profile != "remote" {
		cfg.Profile = "office"
	}
	cfg.Codec = chooseVideoCodec(req.SDP, cfg.Codec, caps)
	clampStreamConfig(selected, &cfg, caps)

	api, err := webRTCForLAN(srv.currentUDPMux(), network.Nets, network.Token == "")
	if err != nil {
		return nil, protocol.SignalOfferResponse{}, err
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, protocol.SignalOfferResponse{}, err
	}

	videoCap := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}
	if cfg.Codec == "h265" {
		videoCap.MimeType = webrtc.MimeTypeH265
	} else if fmtp := chooseH264Fmtp(req.SDP); fmtp != "" {
		videoCap.SDPFmtpLine = fmtp
	}

	// CRITICAL LATENCY FIX: Use DISTINCT stream IDs ("airpane-video" vs "airpane-audio")!
	// Sharing one MediaStream ID causes Chromium's RtpStreamsSynchronizer to artificially delay
	// every video frame by 60-120ms to lip-sync against the WebRTC NetEQ audio jitter buffer!
	videoTrack, err := webrtc.NewTrackLocalStaticRTP(videoCap, "video", "airpane-video")
	if err != nil {
		_ = pc.Close()
		return nil, protocol.SignalOfferResponse{}, err
	}
	audioTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"audio", "airpane-audio",
	)
	if err != nil {
		_ = pc.Close()
		return nil, protocol.SignalOfferResponse{}, err
	}

	videoSender, err := pc.AddTrack(videoTrack)
	if err != nil {
		_ = pc.Close()
		return nil, protocol.SignalOfferResponse{}, err
	}
	audioSender, err := pc.AddTrack(audioTrack)
	if err != nil {
		_ = pc.Close()
		return nil, protocol.SignalOfferResponse{}, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	sess := &Session{
		ID:           uuid.NewString()[:8],
		RemoteAddr:   remoteAddr,
		networkToken: network.Token,
		ConnectedAt:  time.Now(),
		server:       srv,
		pc:           pc,
		videoTrk:     videoTrack,
		audioTrk:     audioTrack,
		videoNorm:    newRTPNormalizer(90000),
		audioNorm:    newRTPNormalizer(48000),
		videoPacer:   newRTPBurstPacer(cfg.BitrateKbps, cfg.FPS),
		injector:     winapi.NewInputInjector(),
		ctx:          ctx,
		cancel:       cancel,
		cfg:          cfg,
		display:      selected,
		status: protocol.StreamStatus{
			DisplayID:   selected.ID,
			Width:       selected.Width,
			Height:      selected.Height,
			FPS:         cfg.FPS,
			BitrateKbps: cfg.BitrateKbps,
			Profile:     cfg.Profile,
			Encoder:     "初始化中...",
			AudioActive: false,
			HostMemMB:   winapi.CurrentWorkingSetMB(),
		},
	}

	// Parse video RTCP for PLI/FIR keyframe recovery & keep Pion NACK/SR-RR interceptors active
	readVideoRTCP(videoSender, sess.handleKeyframeRequest)
	drainRTCP(audioSender)

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		label := dc.Label()
		if label == "control" {
			sess.mu.Lock()
			sess.controlDC = dc
			sess.mu.Unlock()
			dc.OnOpen(func() {
				sess.pushStatus()
			})
		}
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			if !msg.IsString {
				sess.handleBinaryInput(dc, msg.Data)
				return
			}
			sess.handleDataMessage(msg.Data)
		})
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			sess.startStreaming()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected:
			if state == webrtc.PeerConnectionStateFailed {
				appendHostLog(fmt.Sprintf("session %s (%s) WebRTC ICE failed", sess.ID, sess.RemoteAddr))
			}
			if state == webrtc.PeerConnectionStateDisconnected {
				sess.injector.ReleaseAll()
				sess.watchConnection(4*time.Second, webrtc.PeerConnectionStateDisconnected)
				return
			}
			sess.Close()
		}
	})

	offer := webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  req.SDP,
	}
	if err := pc.SetRemoteDescription(offer); err != nil {
		sess.Close()
		return nil, protocol.SignalOfferResponse{}, fmt.Errorf("SetRemoteDescription: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		sess.Close()
		return nil, protocol.SignalOfferResponse{}, fmt.Errorf("CreateAnswer: %w", err)
	}

	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		sess.Close()
		return nil, protocol.SignalOfferResponse{}, fmt.Errorf("SetLocalDescription: %w", err)
	}
	const gatherCap = 450 * time.Millisecond
	select {
	case <-gatherDone:
	case <-time.After(gatherCap):
	}

	// Look up negotiated RTP header extension ID for playout-delay (min=0ms, max=0ms)
	for _, ext := range videoSender.GetParameters().HeaderExtensions {
		if ext.URI == playoutDelayExtURI && ext.ID > 0 && ext.ID <= 14 {
			sess.playoutDelayExtID = uint8(ext.ID)
			var tmpl rtp.Header
			if tmpl.SetExtension(uint8(ext.ID), zeroPlayoutDelayPayload) == nil {
				sess.playoutDelayExts = tmpl.Extensions
			}
			break
		}
	}

	_, mac := discovery.PreferredAddress(network.Nets)
	localDesc := pc.LocalDescription()
	resp := protocol.SignalOfferResponse{
		SessionID: sess.ID,
		SDP:       localDesc.SDP,
		Type:      localDesc.Type.String(),
		HostMAC:   mac,
		Caps:      caps.ToProtocol(),
		Displays:  displays,
		Active:    sess.getStatus(),
	}

	// Only keep a reference to the session while the handshake is pending.
	sess.watchConnection(20*time.Second, webrtc.PeerConnectionStateNew, webrtc.PeerConnectionStateConnecting)

	return sess, resp, nil
}

// A disconnected session has a short recovery window. Cancel the previous
// watchdog on every transition so it cannot close a later connection or
// retain a closed peer and its buffers for the rest of the timeout.
func (s *Session) watchConnection(timeout time.Duration, pending ...webrtc.PeerConnectionState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !slices.Contains(pending, s.pc.ConnectionState()) {
		return
	}
	s.stopConnectionTimerLocked()
	var timer *time.Timer
	timer = time.AfterFunc(timeout, func() {
		s.closeIf(func() bool {
			return s.connectionTimer == timer && slices.Contains(pending, s.pc.ConnectionState())
		})
	})
	s.connectionTimer = timer
}

func (s *Session) stopConnectionTimerLocked() {
	if s.connectionTimer != nil {
		s.connectionTimer.Stop()
		s.connectionTimer = nil
	}
}

func (s *Session) writeVideoRTP(pkt *rtp.Packet) {
	if s.playoutDelayExtID > 0 {
		pkt.Extension = true
		if pkt.ExtensionProfile == 0 {
			pkt.ExtensionProfile = 0xBEDE // RFC 5285 1-byte header extension
		}
		// 3 zero bytes = min_playout_delay=0ms, max_playout_delay=0ms -> Chromium 0ms interactive render!
		// Fast path: FFmpeg raw RTP packets have no prior extensions -> reuse pre-built slice (0 allocs).
		if len(pkt.Extensions) == 0 && len(s.playoutDelayExts) == 1 {
			pkt.Extensions = s.playoutDelayExts
		} else {
			_ = pkt.SetExtension(s.playoutDelayExtID, zeroPlayoutDelayPayload)
		}
	}
	s.videoPacer.Pace(pkt.Timestamp, len(pkt.Payload)+16)
	_ = s.videoTrk.WriteRTP(pkt)
}

func (s *Session) startStreaming() {
	s.mu.Lock()
	if s.closed || s.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		s.mu.Unlock()
		return
	}
	s.stopConnectionTimerLocked()
	if s.videoPipe != nil {
		s.mu.Unlock()
		return
	}
	disp := s.display
	cfg := s.cfg
	s.mu.Unlock()

	s.restartVideo(disp, cfg)
	s.setAudio(cfg.Audio)
}

// Called under s.mu. Audio may keep playing while video is paused.
func (s *Session) updateMediaResourcesLocked() {
	if s.videoPipe == nil && s.cancelCursor != nil {
		s.cancelCursor()
		s.cancelCursor = nil
	}
	if s.videoPipe != nil || s.audioSubbed {
		if s.releaseHiResTimer == nil {
			s.releaseHiResTimer = winapi.AcquireHighResTimer()
		}
	} else if s.releaseHiResTimer != nil {
		s.releaseHiResTimer()
		s.releaseHiResTimer = nil
	}
}

func (s *Session) replayInitialFrame(expectedGen uint64) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	if s.closed || s.paused || s.pipeGen != expectedGen || s.frameCount != 1 || !s.initFrameDone || len(s.initFramePkts) == 0 {
		s.mu.Unlock()
		return
	}
	if time.Since(s.lastReplayAt) < 300*time.Millisecond {
		s.mu.Unlock()
		return
	}
	s.lastReplayAt = time.Now()
	// No writers append after the first marker. A concurrent Close only
	// drops the session's reference and cannot invalidate this local slice.
	cached := s.initFramePkts
	s.mu.Unlock()
	s.videoNorm.ReplayFrame(cached, s.writeVideoRTP)
}

// handleKeyframeRequest responds to RTCP PLI / FIR from the client browser:
//   - If desktop is still static on initial frame #1, replays the cached IDR instantaneously (0ms!).
//   - In Office mode (dup_frames=0, 5s GOP) where a static screen will never emit another natural IDR,
//     or if Game mode has stalled >1.5s, rate-limited restarts the pipeline to force a fresh live IDR.
//   - During smooth live Game mode (1s natural GOP), avoids interrupting 60/120fps gameplay pacing.
func (s *Session) handleKeyframeRequest() {
	s.mu.Lock()
	if s.closed || s.paused || s.videoPipe == nil {
		s.mu.Unlock()
		return
	}
	if s.frameCount == 1 && s.initFrameDone && len(s.initFramePkts) > 0 {
		gen := s.pipeGen
		s.mu.Unlock()
		s.replayInitialFrame(gen)
		return
	}
	if s.cfg.Profile == "game" && !s.lastFrameAt.IsZero() && time.Since(s.lastFrameAt) < 1500*time.Millisecond {
		s.mu.Unlock()
		return
	}
	// Rate-limit live IDR pipeline nudge to at most once every 2.5 seconds
	if time.Since(s.lastRestartAt) < 2500*time.Millisecond {
		s.mu.Unlock()
		return
	}
	s.lastRestartAt = time.Now()
	gen := s.pipeGen
	s.mu.Unlock()

	go func() {
		s.videoMu.Lock()
		defer s.videoMu.Unlock()
		s.mu.Lock()
		if s.closed || s.paused || gen != s.pipeGen {
			s.mu.Unlock()
			return
		}
		disp, cfg := s.display, s.cfg
		s.mu.Unlock()
		s.restartVideoLocked(disp, cfg)
	}()
}

func (s *Session) restartVideo(disp protocol.DisplayInfo, cfg protocol.StreamConfig) {
	s.videoMu.Lock()
	defer s.videoMu.Unlock()
	s.restartVideoLocked(disp, cfg)
}

func (s *Session) restartVideoLocked(disp protocol.DisplayInfo, cfg protocol.StreamConfig) {
	// The display watcher sleeps when all viewers are paused. Check for a
	// monitor change before selecting an output for the first resumed frame.
	s.mu.Lock()
	resuming := s.status.Paused && !s.paused
	s.mu.Unlock()
	if latest, err := s.server.getDisplaysCached(resuming); err == nil && len(latest) > 0 {
		disp = resolveDisplay(latest, disp)
		cfg.DisplayID = disp.ID
		clampStreamConfig(disp, &cfg, capture.DetectCapabilities())
	}
	s.writeMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.writeMu.Unlock()
		return
	}
	if s.videoPipe != nil {
		s.videoPipe.Stop()
		s.videoPipe = nil
	}
	s.pipeGen++
	myGen := s.pipeGen
	s.frameCount = 0
	s.initFramePkts = nil
	s.initFrameTruncated = false
	s.initFrameDone = false
	s.lastRestartAt = time.Now()
	s.lastReplayAt = time.Time{}
	s.lastFrameAt = time.Time{}
	s.videoNorm.ResetStream()
	s.videoPacer.Configure(cfg.BitrateKbps, cfg.FPS)
	s.writeMu.Unlock()

	s.display = disp
	// Preserve live cfg.Audio so set_stream audio toggles aren't overwritten by a stale snapshot
	cfg.Audio = s.cfg.Audio
	s.cfg = cfg
	s.status.DisplayID = disp.ID
	s.status.Width = disp.Width
	s.status.Height = disp.Height
	s.status.FPS = cfg.FPS
	s.status.BitrateKbps = cfg.BitrateKbps
	s.status.Profile = cfg.Profile
	s.status.HostMemMB = winapi.CurrentWorkingSetMB()
	if s.paused {
		s.updateMediaResourcesLocked()
		s.status.Paused = true
		s.status.Encoder = "已暂停画面"
		s.status.Warning = ""
		s.mu.Unlock()
		s.pushStatus()
		s.server.notifyStateChanged()
		return
	}
	s.status.Paused = false
	s.status.Encoder = "启动中..."
	s.status.Warning = ""
	isOffice := cfg.Profile != "game"

	pipe := capture.NewVideoPipeline(disp, cfg, func(pkt *rtp.Packet) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		var scheduleStaticReplay bool
		s.mu.Lock()
		// Drop any trailing RTP packet from a superseded/paused/closed pipeline BEFORE normalizing or writing!
		if s.closed || s.paused || s.pipeGen != myGen {
			s.mu.Unlock()
			return
		}
		if s.frameCount == 0 {
			if !s.initFrameTruncated {
				if len(s.initFramePkts) < 2048 {
					s.initFramePkts = append(s.initFramePkts, pkt.Clone())
				} else {
					// 4K IDR exceeded cache cap — discard partial cache rather than replaying corrupt truncated IDR!
					s.initFrameTruncated = true
					s.initFramePkts = nil
				}
			}
			if pkt.Marker {
				s.frameCount = 1
				s.lastFrameAt = time.Now()
				if !s.initFrameTruncated && len(s.initFramePkts) > 0 {
					s.initFrameDone = true
					if isOffice {
						scheduleStaticReplay = true
					}
				}
			}
		} else if pkt.Marker {
			s.frameCount++
			s.lastFrameAt = time.Now()
			if s.frameCount > 1 && s.initFramePkts != nil {
				s.initFramePkts = nil // no longer latest frame; free cache immediately
			}
		}
		s.mu.Unlock()

		s.videoNorm.NormalizeInPlaceOwned(pkt)
		s.writeVideoRTP(pkt)

		if scheduleStaticReplay {
			// Safety net for static Office desktops (dup_frames=0): if the desktop doesn't change
			// within 180ms after initial frame #1, replay frame #1 once so Chromium's newly-bound
			// decoder is guaranteed to paint the screen quickly!
			time.AfterFunc(180*time.Millisecond, func() {
				s.replayInitialFrame(myGen)
			})
		}
	}, func(encLabel, warn string) {
		s.mu.Lock()
		if s.closed || s.pipeGen != myGen {
			s.mu.Unlock()
			return
		}
		s.status.Encoder = encLabel
		s.status.Warning = warn
		s.mu.Unlock()
		s.pushStatus()
		s.server.notifyStateChanged()
	})
	s.videoPipe = pipe
	s.updateMediaResourcesLocked()
	if s.cancelCursor == nil {
		cursorCtx, stop := context.WithCancel(s.ctx)
		s.cancelCursor = stop
		go s.monitorInput(cursorCtx)
		go winapi.WatchCursorShape(cursorCtx, func(css string) {
			if cursorCtx.Err() == nil {
				s.SendControl(protocol.ControlMessage{Type: "cursor", Text: css})
			}
		})
	}
	s.mu.Unlock()

	if err := pipe.Start(s.ctx); err != nil {
		s.mu.Lock()
		if !s.closed && s.pipeGen == myGen {
			s.videoPipe = nil
			s.updateMediaResourcesLocked()
			s.status.Encoder = "启动失败"
			s.status.Warning = err.Error()
		}
		s.mu.Unlock()
		s.pushStatus()
	}
	s.server.notifyStateChanged()
}

func (s *Session) setAudio(enable bool) {
	s.audioMu.Lock()
	defer s.audioMu.Unlock()

	hostCfg := s.server.cfgStore.Get()
	want := enable && hostCfg.AudioEnabled

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	already := s.audioSubbed
	s.cfg.Audio = enable
	s.mu.Unlock()

	if want && !already {
		s.audioNorm.ResetStream()
		err := s.server.audio.Subscribe(s.ID, func(pkt *rtp.Packet) {
			s.audioNorm.NormalizeInPlace(pkt)
			_ = s.audioTrk.WriteRTP(pkt)
		})
		s.mu.Lock()
		if s.closed {
			s.audioSubbed = false
			s.status.AudioActive = false
			s.mu.Unlock()
			// Session closed concurrently while subscribing -> immediately unsubscribe so WASAPI never leaks!
			s.server.audio.Unsubscribe(s.ID)
			return
		}
		if err == nil {
			s.audioSubbed = true
			s.status.AudioActive = true
		} else {
			s.status.AudioActive = false
			s.status.Warning = err.Error()
		}
		s.updateMediaResourcesLocked()
		s.mu.Unlock()
		s.pushStatus()
		s.server.notifyStateChanged()
	} else if !want && already {
		s.server.audio.Unsubscribe(s.ID)
		s.mu.Lock()
		s.audioSubbed = false
		s.status.AudioActive = false
		s.updateMediaResourcesLocked()
		s.mu.Unlock()
		s.pushStatus()
		s.server.notifyStateChanged()
	}
}

// handleBinaryInput handles zero-JSON binary packets on the unordered input-fast channel:
// 5-byte mouse deltas/coords (1000Hz gaming mice) and 9-byte unordered RTT ping echoes.
func (s *Session) handleBinaryInput(dc *webrtc.DataChannel, data []byte) {
	if len(data) == 0 {
		return
	}
	if data[0] == binOpPing && len(data) == 9 {
		if dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen {
			_ = dc.Send(data)
		}
		return
	}
	if len(data) < 5 || !s.server.cfgStore.Get().AllowControl {
		return
	}
	switch data[0] {
	case binOpMouseAbs:
		ux := binary.BigEndian.Uint16(data[1:3])
		uy := binary.BigEndian.Uint16(data[3:5])
		s.mu.Lock()
		geom := protocol.DisplayInfo{X: s.display.X, Y: s.display.Y, Width: s.display.Width, Height: s.display.Height}
		s.mu.Unlock()
		s.injector.MoveMouseAbsolute(geom, float64(ux)/65535.0, float64(uy)/65535.0)
	case binOpMouseRel:
		dx := int32(int16(binary.BigEndian.Uint16(data[1:3])))
		dy := int32(int16(binary.BigEndian.Uint16(data[3:5])))
		s.injector.MoveMouseRelative(dx, dy)
	}
}

func (s *Session) handleDataMessage(raw []byte) {
	var msg protocol.ControlMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}

	allowControl := s.server.cfgStore.Get().AllowControl

	switch msg.Type {
	case "mouse_move":
		if allowControl {
			s.mu.Lock()
			disp := s.display
			s.mu.Unlock()
			s.injector.MoveMouseAbsolute(disp, msg.X, msg.Y)
		}
	case "mouse_rel":
		if allowControl {
			s.injector.MoveMouseRelative(msg.DX, msg.DY)
		}
	case "mouse_btn":
		if allowControl {
			s.mu.Lock()
			disp := s.display
			s.mu.Unlock()
			s.injector.MouseButton(disp, msg.Button, msg.Down, msg.HasPos, msg.X, msg.Y)
		}
	case "mouse_wheel":
		if allowControl {
			s.injector.MouseWheel(msg.DX, msg.DY)
		}
	case "key":
		if allowControl {
			s.injector.KeyEvent(msg.VK, msg.Scan, msg.Down, msg.Extended)
		}
	case "unicode_text":
		if allowControl && msg.Text != "" {
			s.injector.SendUnicodeText(msg.Text)
		}
	case "combo":
		if allowControl {
			s.sendPresetCombo(msg.Text)
		}
	case "release_all_keys":
		s.injector.ReleaseAll()
	case "show_desktop":
		if allowControl && !winapi.SessionLocked() {
			s.requestDesktop()
		}
	case "clipboard":
		if s.IsClosed() {
			return
		}
		// Legacy/automatic clipboard sync has no request ID or receipt.
		if msg.TS == 0 {
			if allowControl && msg.Text != "" && !winapi.SessionLocked() {
				_ = s.server.clipSync.ApplyRemote(msg.Text)
			}
			return
		}
		s.SendControl(clipboardReceipt(msg, allowControl, winapi.SessionLocked(), s.server.clipSync.CopyForSession))
	case "ping":
		s.SendControl(protocol.ControlMessage{Type: "pong", TS: msg.TS})
	case "privacy_screen":
		if allowControl && msg.PrivacyScreen != nil {
			if err := s.server.SetPrivacyScreen(*msg.PrivacyScreen); err != nil {
				s.SendControl(protocol.ControlMessage{Type: "error", Error: err.Error()})
			}
		}
	case "switch_display":
		displays, err := s.server.getDisplaysCached(false)
		if err != nil {
			return
		}
		for _, d := range displays {
			if d.ID == msg.DisplayID {
				s.mu.Lock()
				cfg := s.cfg
				unchanged := s.display == d && s.videoPipe != nil
				cfg.DisplayID = d.ID
				s.mu.Unlock()
				if unchanged {
					s.pushStatus()
					return
				}
				s.injector.ReleaseAll()
				// Apply the viewer's per-display preset in this single restart.
				if msg.FPS > 0 {
					cfg.FPS = msg.FPS
				}
				if msg.BitrateKbps > 0 {
					cfg.BitrateKbps = msg.BitrateKbps
				}
				clampStreamConfig(d, &cfg, capture.DetectCapabilities())
				s.restartVideo(d, cfg)
				break
			}
		}
	case "set_stream":
		s.mu.Lock()
		cfg := s.cfg
		disp := s.display
		wasPaused := s.paused
		s.mu.Unlock()
		before := cfg

		videoChanged := false
		if msg.FPS > 0 && msg.FPS != cfg.FPS {
			cfg.FPS = msg.FPS
			videoChanged = true
		}
		if msg.BitrateKbps > 0 && msg.BitrateKbps != cfg.BitrateKbps {
			cfg.BitrateKbps = msg.BitrateKbps
			videoChanged = true
		}
		if msg.Profile != "" && msg.Profile != cfg.Profile {
			cfg.Profile = msg.Profile
			videoChanged = true
		}
		if msg.MaxHeight != nil && *msg.MaxHeight >= 0 && *msg.MaxHeight != cfg.MaxHeight {
			cfg.MaxHeight = *msg.MaxHeight
			videoChanged = true
		}
		if msg.CaptureMode != "" && msg.CaptureMode != cfg.CaptureMode {
			cfg.CaptureMode = msg.CaptureMode
			videoChanged = true
		}
		if msg.DrawMouse != nil {
			prevDM := cfg.DrawMouse != nil && *cfg.DrawMouse
			if *msg.DrawMouse != prevDM {
				v := *msg.DrawMouse
				cfg.DrawMouse = &v
				videoChanged = true
			}
		}
		if msg.Paused != nil && *msg.Paused != wasPaused {
			s.mu.Lock()
			s.paused = *msg.Paused
			s.mu.Unlock()
			videoChanged = true
		}
		if msg.Audio != nil {
			cfg.Audio = *msg.Audio
			s.setAudio(*msg.Audio)
		}
		if allowControl && msg.PrivacyScreen != nil {
			if err := s.server.SetPrivacyScreen(*msg.PrivacyScreen); err != nil {
				s.SendControl(protocol.ControlMessage{Type: "error", Error: err.Error()})
			}
		}
		if videoChanged {
			clampStreamConfig(disp, &cfg, capture.DetectCapabilities())
			before.Audio = cfg.Audio
			if cfg == before && (msg.Paused == nil || *msg.Paused == wasPaused) {
				s.pushStatus()
				return
			}
			s.restartVideo(disp, cfg)
		}
	}
}

func (s *Session) sendPresetCombo(name string) {
	pressCombo := func(keys ...uint16) {
		if !s.injector.Combo(keys...) && !winapi.SessionLocked() {
			if name == "desktop" {
				// Older viewers only know the Win+D preset.
				s.requestDesktop()
				return
			}
			s.SendControl(protocol.ControlMessage{Type: "error", Error: "Windows 未接收完整快捷键，请检查被控端的前台窗口权限"})
		}
	}
	switch name {
	case "taskmgr": // Ctrl + Shift + Esc
		pressCombo(0xA2, 0xA0, 0x1B)
	case "desktop": // Win + D
		pressCombo(0x5B, 0x44)
	case "alttab": // Alt + Tab
		pressCombo(0xA4, 0x09)
	case "altf4": // Alt + F4
		pressCombo(0xA4, 0x73)
	case "winl": // Win + L
		pressCombo(0x5B, 0x4C)
	case "winr": // Win + R
		pressCombo(0x5B, 0x52)
	}
}

func clipboardReceipt(msg protocol.ControlMessage, allowed, locked bool, write func(string) error) protocol.ControlMessage {
	reply := protocol.ControlMessage{Type: "clipboard_ack", TS: msg.TS}
	switch {
	case !allowed:
		reply.Error = "对方未允许远程操控"
	case locked:
		reply.Error = "对方电脑已锁屏"
	case msg.Text == "" || len(msg.Text) > protocol.MaxSessionTextBytes || strings.ContainsRune(msg.Text, 0):
		reply.Error = "文字为空、过长或包含无效字符"
	case write(msg.Text) != nil:
		reply.Error = "对方剪贴板正忙，请重试"
	}
	return reply
}

func (s *Session) SendControl(msg protocol.ControlMessage) {
	s.mu.Lock()
	dc := s.controlDC
	s.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	if b, err := json.Marshal(msg); err == nil {
		_ = dc.SendText(string(b))
	}
}

func (s *Session) pushStatus() {
	st := s.getStatus()
	st.HostMemMB = winapi.CurrentWorkingSetMB()
	displays, _ := s.server.getDisplaysCached(false)
	hc := capture.DetectCapabilities().ToProtocol()
	s.SendControl(protocol.ControlMessage{
		Type:     "status",
		Status:   &st,
		Displays: displays,
		Caps:     &hc,
	})
}

func (s *Session) getStatus() protocol.StreamStatus {
	s.mu.Lock()
	st := s.status
	s.mu.Unlock()
	if s.server != nil {
		st.PrivacyScreen = s.server.PrivacyScreenEnabled()
		st.Locked = winapi.SessionLocked()
		st.ClipboardAck = true
		st.ControlDisabled = !s.server.cfgStore.Get().AllowControl
	}
	return st
}

func (s *Session) Snapshot() SessionSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionSnapshot{
		ID:          s.ID,
		RemoteAddr:  s.RemoteAddr,
		DisplayID:   s.display.ID,
		DisplayName: s.display.Label,
		Encoder:     s.status.Encoder,
		AudioActive: s.status.AudioActive,
		ConnectedAt: s.ConnectedAt.Unix(),
	}
}

func (s *Session) Close() {
	s.closeIf(nil)
}

// Check a timeout against the current connection under the same lock as closing.
func (s *Session) closeIf(expired func() bool) {
	s.mu.Lock()
	if s.closed || (expired != nil && !expired()) {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.stopConnectionTimerLocked()
	pipe := s.videoPipe
	s.videoPipe = nil
	s.initFramePkts = nil
	s.audioSubbed = false
	s.updateMediaResourcesLocked()
	s.mu.Unlock()

	s.injector.ReleaseAll()
	if pipe != nil {
		pipe.Stop()
	}
	// Always unsubscribe unconditionally so a racing setAudio() can never leak WASAPI!
	s.server.audio.Unsubscribe(s.ID)
	s.cancel()
	_ = s.pc.Close()
	s.server.removeSession(s.ID)
}
