//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// LANPorts comes from the running host, never from the web client.
type LANPorts struct {
	TCP, Discovery, Media int
}

type LANAccess struct {
	Networks      []LANProfile `json:"networks"`
	FirewallReady bool         `json:"firewall_ready"`
}

func (p LANPorts) valid() bool {
	return p.TCP > 0 && p.TCP <= 65535 && p.Discovery > 0 && p.Discovery <= 65535 &&
		p.Media >= 0 && p.Media <= 65535
}

func (p LANPorts) Inspect() (LANAccess, error) {
	result := LANAccess{Networks: []LANProfile{}}
	err := withNetworkCOM(func() error {
		err := visitProfiles(func(profile LANProfile, _ func() error) error {
			result.Networks = append(result.Networks, profile)
			return nil
		})
		if err != nil || len(result.Networks) == 0 {
			return err
		}
		return p.withFirewall(func(rules *ole.IDispatch, wanted []lanRule) error {
			result.FirewallReady = rulesReady(rules, wanted)
			return nil
		})
	})
	return result, err
}

func (p LANPorts) Request(token string) error {
	if !p.valid() || token == "" {
		return ErrNetworkChanged
	}
	// Match the current OS-generated token before constructing any command line.
	var selected LANProfile
	err := withNetworkCOM(func() error {
		return visitProfiles(func(profile LANProfile, _ func() error) error {
			if profile.Token == token {
				selected = profile
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	if selected.Token == "" {
		return ErrNetworkChanged
	}
	if IsCurrentProcessElevated() {
		err = p.apply(selected.Token)
	} else {
		err = p.elevate(selected.Token)
	}
	if err != nil {
		return err
	}
	// NLM may publish a category change just after the helper exits.
	// Don't report success based on a different ready connection.
	for attempt := 0; attempt < 8; attempt++ {
		access, err := p.Inspect()
		if err == nil && access.readyFor(selected) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("暂时无法确认网络已就绪，请重新检查当前网络")
}

func (a LANAccess) readyFor(selected LANProfile) bool {
	for _, profile := range a.Networks {
		if a.FirewallReady && selected.readyToken != "" && selected.readyToken == profile.Token &&
			(profile.Category == "private" || profile.Category == "domain") {
			return true
		}
	}
	return false
}

func (p LANPorts) elevate(selected string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := fmt.Sprintf("--allow-lan-network=%s --apply-firewall-tcp=%d --apply-firewall-udp=%s",
		selected, p.TCP, formatUniquePorts([]int{p.Discovery, p.Media}))
	err = ShellExecuteRunAs(exe, args, true)
	var exit helperExitError
	if errors.As(err, &exit) {
		switch exit {
		case NetworkChangedExit:
			return ErrNetworkChanged
		case NetworkPolicyExit:
			return errors.New("Windows 未允许将此网络设为专用，请检查管理员策略")
		default:
			return errors.New("未能配置 AirPane 防火墙规则，请检查 Windows 防火墙和管理员策略")
		}
	}
	return err
}

const (
	NetworkChangedExit = 41
	NetworkPolicyExit  = 42
)

var ErrNetworkPolicy = errors.New("Windows 拒绝修改网络类型")

// ApplyLANAccess runs in a single elevated helper. A legacy invocation with
// ports alone has no network approval and must not make any changes.
func ApplyLANAccess(token, tcpCSV, udpCSV string) error {
	tcp, errTCP := parsePortList(tcpCSV)
	udp, errUDP := parsePortList(udpCSV)
	if token == "" || errTCP != nil || errUDP != nil || len(tcp) != 1 || len(udp) < 1 || len(udp) > 2 {
		return errors.New("缺少有效的网络或端口")
	}
	p := LANPorts{TCP: tcp[0], Discovery: udp[0]}
	if len(udp) == 2 {
		p.Media = udp[1]
	}
	return p.apply(token)
}

func (p LANPorts) apply(token string) error {
	return withNetworkCOM(func() error {
		return configureLAN(token, visitProfiles, func() error {
			return p.withFirewall(installRules)
		})
	})
}

// Reject a stale choice both after UAC and immediately before a category
// change. A failed firewall setup must leave the public network public.
func configureLAN(token string, enumerate func(profileVisitor) error, firewall func() error) error {
	var target LANProfile
	find := func(change bool) error {
		matched := false
		err := enumerate(func(profile LANProfile, makePrivate func() error) error {
			if token == "" || token != profile.Token || matched {
				return nil
			}
			matched = true
			target = profile
			if change && profile.Category == "public" {
				if err := makePrivate(); err != nil {
					if errors.Is(err, ErrNetworkChanged) {
						return err
					}
					return fmt.Errorf("%w: %v", ErrNetworkPolicy, err)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !matched {
			return ErrNetworkChanged
		}
		return nil
	}
	if err := find(false); err != nil {
		return err
	}
	if err := firewall(); err != nil {
		return err
	}
	if target.Category == "public" {
		return find(true)
	}
	return nil
}

type lanRule struct {
	name, program, port string
	protocol            int32
}

func (p LANPorts) rules(exe string) []lanRule {
	// If the WebRTC mux falls back to ephemeral UDP, scope by executable and subnet.
	media := strconv.Itoa(p.Media)
	if p.Media == 0 {
		media = "*"
	}
	return []lanRule{
		{"AirPane Host TCP", exe, strconv.Itoa(p.TCP), 6},
		{"AirPane Host UDP Discover", exe, strconv.Itoa(p.Discovery), 17},
		{"AirPane Host WebRTC", exe, media, 17},
	}
}

func createDispatch(progID string) (*ole.IDispatch, error) {
	obj, err := oleutil.CreateObject(progID)
	if err != nil {
		return nil, err
	}
	defer obj.Release()
	return obj.QueryInterface(ole.IID_IDispatch)
}

func (p LANPorts) withFirewall(fn func(*ole.IDispatch, []lanRule) error) error {
	if !p.valid() {
		return errors.New("无效的本机端口")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	policy, err := createDispatch("HNetCfg.FwPolicy2")
	if err != nil {
		return err
	}
	defer policy.Release()
	rules, err := policy.GetProperty("Rules")
	if err != nil {
		return err
	}
	defer rules.Clear()
	return fn(rules.ToIDispatch(), p.rules(exe))
}

// Keep the inspection and installation properties identical. Protocol must
// precede LocalPorts. Profiles 1 | 2 = domain + private, never public (4).
func (r lanRule) properties() []struct {
	name  string
	value any
} {
	return []struct {
		name  string
		value any
	}{
		{"Name", r.name}, {"ApplicationName", r.program}, {"Protocol", r.protocol},
		{"LocalPorts", r.port}, {"RemoteAddresses", "LocalSubnet"}, {"Profiles", int32(3)},
		{"Direction", int32(1)}, {"Action", int32(1)}, {"Enabled", true},
	}
}

func (r lanRule) matches(obj *ole.IDispatch) bool {
	for _, prop := range r.properties() {
		v, err := obj.GetProperty(prop.name)
		if err != nil {
			return false
		}
		value := v.Value()
		v.Clear()
		if s, ok := prop.value.(string); ok {
			got, ok := value.(string)
			if !ok || !strings.EqualFold(got, s) {
				return false
			}
		} else if value != prop.value {
			return false
		}
	}
	return true
}

func rulesReady(rules *ole.IDispatch, wanted []lanRule) bool {
	for _, r := range wanted {
		item, err := rules.CallMethod("Item", r.name)
		if err != nil {
			return false
		}
		matches := item.ToIDispatch() != nil && r.matches(item.ToIDispatch())
		item.Clear()
		if !matches {
			return false
		}
	}
	return true
}

func (r lanRule) build() (*ole.IDispatch, error) {
	obj, err := createDispatch("HNetCfg.FWRule")
	if err != nil {
		return nil, err
	}
	for _, prop := range r.properties() {
		value, err := obj.PutProperty(prop.name, prop.value)
		if err != nil {
			obj.Release()
			return nil, fmt.Errorf("设置 %s: %w", prop.name, err)
		}
		value.Clear()
	}
	return obj, nil
}

func installRules(rules *ole.IDispatch, wanted []lanRule) error {
	if rulesReady(rules, wanted) {
		return nil
	}
	for _, r := range wanted {
		obj, err := r.build()
		if err != nil {
			return err
		}
		defer obj.Release()
		// INetFwRules::Add replaces an existing rule with the same identifier.
		added, err := rules.CallMethod("Add", obj)
		if err != nil {
			return err
		}
		added.Clear()
	}
	if !rulesReady(rules, wanted) {
		return errors.New("无法确认 Windows 防火墙已启用 AirPane 规则")
	}
	return nil
}
