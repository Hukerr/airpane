package mesh

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const defaultEasyTierLinuxVersion = "v2.6.4"

var (
	safeVersionRe     = regexp.MustCompile(`^v\d+\.\d+\.\d+(?:-[A-Za-z0-9._-]+)?$`)
	safeRelaySecretRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,48}$`)
	safeShellTokenRe  = regexp.MustCompile(`^[A-Za-z0-9._:/@-]+$`)
)

// RelayDeployGuide bundles copy-pasteable deployment commands for a user's own
// EasyTier bootstrap/relay server (Linux systemd one-liner, Docker, and Baota supervisor).
type RelayDeployGuide struct {
	Host             string   `json:"host,omitempty"`
	Port             int      `json:"port"`
	ServerLabel      string   `json:"server_label,omitempty"`
	Peers            []string `json:"peers,omitempty"`
	NetworkName      string   `json:"network_name"`
	WhitelistEnabled bool     `json:"whitelist_enabled"`
	Version          string   `json:"version"`
	RelaySecret      string   `json:"relay_secret"`
	LinuxCmd         string   `json:"linux_cmd"`
	DockerCmd        string   `json:"docker_cmd"`
	BtCmd            string   `json:"bt_cmd"`
	LinuxDownloadURL string   `json:"linux_dl_url"`
}

func quotePOSIX(s string) string {
	if safeShellTokenRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func quoteSystemd(s string) string {
	if safeShellTokenRe.MatchString(s) {
		return s
	}
	esc := strings.ReplaceAll(s, `\`, `\\`)
	esc = strings.ReplaceAll(esc, `"`, `\"`)
	esc = strings.ReplaceAll(esc, `%`, `%%`)
	return `"` + esc + `"`
}

func parseGuideServer(raw string) (host string, port int, peers []string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", DefaultRelayPort, nil, nil
	}
	peers = CleanPeerList([]string{s})
	if len(peers) == 0 {
		return "", 0, nil, fmt.Errorf("服务器地址格式无效，请填写 IP 或域名（例如 203.0.113.10 或 relay.example.com:11010）")
	}
	u, uErr := url.Parse(peers[0])
	if uErr != nil || u.Host == "" {
		return "", DefaultRelayPort, peers, nil
	}
	h, pStr, splitErr := net.SplitHostPort(u.Host)
	if splitErr != nil {
		return "", DefaultRelayPort, peers, nil
	}
	p, pErr := strconv.Atoi(pStr)
	if pErr != nil || p < 1 || p > 65535 {
		p = DefaultRelayPort
	}
	return h, p, peers, nil
}

// BuildRelayDeployGuide produces copy-paste commands to run a lightweight EasyTier relay
// (--no-tun) on the user's own Linux VPS with optional network-name anti-abuse whitelist.
func BuildRelayDeployGuide(rawServer, networkName, version, relaySecret string, whitelistEnabled bool) (RelayDeployGuide, error) {
	host, port, peers, err := parseGuideServer(rawServer)
	if err != nil {
		return RelayDeployGuide{}, err
	}
	ver := strings.TrimSpace(version)
	if !safeVersionRe.MatchString(ver) {
		ver = defaultEasyTierLinuxVersion
	}
	sec := strings.TrimSpace(relaySecret)
	if !safeRelaySecretRe.MatchString(sec) {
		sec = randomToken(16)
	}
	netName := strings.TrimSpace(networkName)
	useWL := whitelistEnabled && netName != ""

	buildFlags := func(quoter func(string) string) string {
		parts := []string{
			"--no-tun",
			"--network-name relay-self",
			"--network-secret " + quoter(sec),
			fmt.Sprintf("-l tcp://0.0.0.0:%d", port),
			fmt.Sprintf("-l udp://0.0.0.0:%d", port),
		}
		if useWL {
			parts = append(parts, "--relay-network-whitelist "+quoter(netName))
		}
		parts = append(parts, "--relay-all-peer-rpc")
		return strings.Join(parts, " ")
	}

	posixFlags := buildFlags(quotePOSIX)
	systemdFlags := buildFlags(quoteSystemd)

	btCmd := "/opt/easytier/easytier-core " + posixFlags
	dockerCmd := fmt.Sprintf(
		"docker run -d --name easytier-relay --restart unless-stopped -p %d:%d/tcp -p %d:%d/udp easytier/easytier:latest %s",
		port, port, port, port, posixFlags,
	)
	linuxDL := fmt.Sprintf(
		"https://github.com/EasyTier/EasyTier/releases/download/%s/easytier-linux-x86_64-%s.zip",
		ver, ver,
	)

	// Self-contained root bash snippet: detects amd64/arm64, extracts with unzip or python3,
	// installs a clean systemd service with auto-restart, and fails clearly if GitHub is blocked.
	linuxCmd := fmt.Sprintf(
		`set -e; VER=%s; ARCH=$(uname -m); case "$ARCH" in x86_64|amd64) A=x86_64;; aarch64|arm64) A=aarch64;; *) echo "不支持的架构: $ARCH"; exit 1;; esac; `+
			`URL="https://github.com/EasyTier/EasyTier/releases/download/${VER}/easytier-linux-${A}-${VER}.zip"; `+
			`mkdir -p /opt/easytier; echo "正在下载 ${URL} ..."; `+
			`curl -fL --connect-timeout 12 --max-time 180 -o /tmp/easytier.zip "$URL" || { echo "下载超时：国内服务器可直接在本机下载 zip，解压出 easytier-core 上传到 /opt/easytier/ 后切到「宝塔守护」标签"; exit 1; }; `+
			`if command -v unzip >/dev/null 2>&1; then unzip -jo /tmp/easytier.zip '*easytier-core' -d /opt/easytier; `+
			`elif command -v python3 >/dev/null 2>&1; then python3 -c "import zipfile; z=zipfile.ZipFile('/tmp/easytier.zip'); m=[n for n in z.namelist() if n.endswith('/easytier-core') or n=='easytier-core'][0]; open('/opt/easytier/easytier-core','wb').write(z.read(m))"; `+
			`else echo "请先安装 unzip (apt install -y unzip)"; exit 1; fi; `+
			`chmod 755 /opt/easytier/easytier-core; rm -f /tmp/easytier.zip; `+
			`cat >/etc/systemd/system/easytier-relay.service <<'EOF'
[Unit]
Description=AirPane EasyTier Relay
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/opt/easytier/easytier-core %s
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload && systemctl enable --now easytier-relay && systemctl is-active --quiet easytier-relay && echo "=== 启动成功！请在云控制台放行 %d (TCP/UDP) ==="`,
		ver, systemdFlags, port,
	)

	label := ""
	if host != "" {
		label = formatServerLabel(host, port)
	}
	return RelayDeployGuide{
		Host:             host,
		Port:             port,
		ServerLabel:      label,
		Peers:            peers,
		NetworkName:      netName,
		WhitelistEnabled: useWL,
		Version:          ver,
		RelaySecret:      sec,
		LinuxCmd:         linuxCmd,
		DockerCmd:        dockerCmd,
		BtCmd:            btCmd,
		LinuxDownloadURL: linuxDL,
	}, nil
}
