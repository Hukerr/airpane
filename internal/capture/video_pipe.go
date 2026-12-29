//go:build windows

package capture

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

type videoReader interface {
	io.ReadCloser
	SetReadDeadline(time.Time) error
}

type videoOutput struct {
	reader videoReader
	writer *os.File // Inherited stdout for FFmpeg. Nil for legacy loopback.
}

// Both endpoints are opened by AirPane before the encoder starts. The name
// is never passed to a child. Only the already-connected write handle is
// inherited. Message mode preserves each AVIO flush as one RTP packet.
func openVideoPipe() (videoOutput, error) {
	name, err := windows.UTF16PtrFromString(`\\.\pipe\AirPane-video-` + rand.Text())
	if err != nil {
		return videoOutput{}, err
	}
	r, err := windows.CreateNamedPipe(name,
		windows.PIPE_ACCESS_INBOUND|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_MESSAGE|windows.PIPE_READMODE_MESSAGE|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1, 0, 512*1024, 0, nil)
	if err != nil {
		return videoOutput{}, err
	}
	w, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.SECURITY_SQOS_PRESENT|windows.SECURITY_ANONYMOUS, 0)
	if err != nil {
		_ = windows.CloseHandle(r)
		return videoOutput{}, err
	}
	var pid uint32
	if windows.GetNamedPipeClientProcessId(r, &pid) != nil || pid != windows.GetCurrentProcessId() {
		_ = windows.CloseHandle(w)
		_ = windows.CloseHandle(r)
		return videoOutput{}, errors.New("视频管道连接来源不匹配")
	}
	return videoOutput{reader: os.NewFile(uintptr(r), "|video-in"), writer: os.NewFile(uintptr(w), "|video-out")}, nil
}

func openVideoUDP() (videoOutput, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return videoOutput{}, err
	}
	_ = conn.SetReadBuffer(4 * 1024 * 1024)
	return videoOutput{reader: conn}, nil
}

func (out videoOutput) args(hevc bool) []string {
	pt := avcPT
	if hevc {
		pt = hevcPT
	}
	a := []string{"-max_delay", "0", "-flush_packets", "1", "-payload_type", strconv.Itoa(pt), "-f", "rtp"}
	if out.writer == nil {
		port := out.reader.(*net.UDPConn).LocalAddr().(*net.UDPAddr).Port
		return append(a, fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", port))
	}
	// Keep SDP and sender reports out of the packet stream. The bare pipe:
	// URL selects stdout and avoids interpreting a descriptor as an SDP host.
	return append(a, "-packetsize", strconv.Itoa(localPacketSize(hevc)), "-rtpflags", "skip_rtcp", "-sdp_file", "NUL", "pipe:")
}

func unsupportedVideoPipe(log string) bool {
	log = strings.ToLower(log)
	for _, hint := range []string{"pipe:", "packetsize", "packet size", "rtpflags", "skip_rtcp", "sdp_file", "sdp file"} {
		if strings.Contains(log, hint) {
			return true
		}
	}
	return false
}
