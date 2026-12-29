//go:build windows

package winapi

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	Networks []LANProfile `json:"networks"`
}

func (p LANPorts) Valid() bool {
	return p.TCP > 0 && p.TCP <= 65535 && p.Discovery > 0 && p.Discovery <= 65535 &&
		p.Media > 0 && p.Media != p.Discovery && p.Media <= 65535
}

func (p LANPorts) Inspect() (LANAccess, error) {
	result := LANAccess{Networks: []LANProfile{}}
	err := withNetworkCOM(func() error {
		profiles, err := currentProfiles()
		if err != nil || len(profiles) == 0 {
			return err
		}
		return p.withFirewall(func(rules *ole.IDispatch, exe string) error {
			existing, err := readLANRules(rules)
			if err != nil {
				return err
			}
			defer existing.release()
			for _, profile := range profiles {
				plan, err := planLANRules(existing, p.rules(exe, profile))
				profile.Ready = err == nil && plan.ready()
				profile.ruleErr = err
				result.Networks = append(result.Networks, profile)
			}
			return nil
		})
	})
	return result, err
}

func findNetwork(token string, read func() ([]LANProfile, error)) (LANProfile, error) {
	if token == "" {
		return LANProfile{}, ErrNetworkChanged
	}
	profiles, err := read()
	if err != nil {
		return LANProfile{}, err
	}
	for _, profile := range profiles {
		if profile.Token == token {
			return profile, nil
		}
	}
	return LANProfile{}, ErrNetworkChanged
}

// ApprovedLAN reads live NLM identity even when a Wi-Fi change reused the
// exact same IP address. No network inspection ever writes Windows settings.
func ApprovedLAN(token string) (profile LANProfile, err error) {
	if token == "" {
		return LANProfile{}, ErrNetworkChanged
	}
	err = withNetworkCOM(func() error {
		var e error
		profile, e = findNetwork(token, currentProfiles)
		return e
	})
	return profile, err
}

func (p LANPorts) Request(token string) error {
	if token == "" {
		return ErrNetworkChanged
	}
	if !p.Valid() {
		return errors.New("AirPane 尚未取得可用的监听端口，请稍后重试")
	}
	access, err := p.Inspect()
	if err != nil {
		return err
	}
	selected, err := findNetwork(token, func() ([]LANProfile, error) { return access.Networks, nil })
	if err != nil || selected.Ready {
		return err
	}
	// Report the specific rule before asking for elevation. The helper
	// still rechecks the full policy after UAC, in case it changed.
	if selected.ruleErr != nil {
		return selected.ruleErr
	}
	if IsCurrentProcessElevated() {
		err = p.apply(selected.Token)
	} else {
		err = p.elevate(selected.Token)
	}
	if err != nil {
		return err
	}
	// Only the same network and all three exact rules count as success.
	for attempt := 0; attempt < 8; attempt++ {
		access, err := p.Inspect()
		if err == nil {
			live, lookupErr := findNetwork(token, func() ([]LANProfile, error) { return access.Networks, nil })
			if lookupErr != nil {
				return lookupErr
			}
			if live.Ready {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("未能确认 AirPane 的防火墙规则，请重新检查当前网络")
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
		case RuleConflictExit:
			return ErrRuleConflict
		default:
			return errors.New("未能配置 AirPane 防火墙规则，请检查 Windows 防火墙和管理员策略")
		}
	}
	return err
}

const (
	NetworkChangedExit = 41
	RuleConflictExit   = 42
)

var ErrRuleConflict = errors.New("请管理员核对 Windows 防火墙中的 AirPane 入站规则，无需关闭防火墙。")

// ApplyLANAccess runs in a single elevated helper. A legacy invocation with
// ports alone has no network approval and must not make any changes.
func ApplyLANAccess(token, tcpCSV, udpCSV string) error {
	tcp, errTCP := parsePortList(tcpCSV)
	udp, errUDP := parsePortList(udpCSV)
	if token == "" || errTCP != nil || errUDP != nil || len(tcp) != 1 || len(udp) != 2 {
		return errors.New("缺少有效的网络或端口")
	}
	p := LANPorts{TCP: tcp[0], Discovery: udp[0], Media: udp[1]}
	return p.apply(token)
}

func (p LANPorts) apply(token string) error {
	return withNetworkCOM(func() error {
		return configureLAN(token, currentProfiles, func(profile LANProfile) error {
			return p.withFirewall(func(rules *ole.IDispatch, exe string) error {
				return installRules(rules, p.rules(exe, profile))
			})
		})
	})
}

// AllowManagedNetwork runs only after explicit approval of the selected
// network and managed login together. It grants access to the protected
// binary only, never to the download or a caller-supplied path.
func (p LANPorts) AllowManagedNetwork(token string) error {
	if !IsCurrentProcessElevated() {
		return errors.New("完整控制需要在本机确认管理员授权")
	}
	if !p.Valid() {
		return ErrControlPorts
	}
	if !ValidControlNetwork(token) {
		return ErrNetworkChanged
	}
	dest, err := ManagedHostPath()
	if err != nil {
		return err
	}
	return withNetworkCOM(func() error {
		return configureLAN(token, currentProfiles, func(profile LANProfile) error {
			return p.withFirewall(func(rules *ole.IDispatch, _ string) error {
				return installRules(rules, p.rules(dest, profile))
			})
		})
	})
}

// CopyApprovedAccess only carries a complete existing allow-list across a
// local move to the protected AirPane path. No input specifies a new path.
func (p LANPorts) CopyApprovedAccess(token string) error {
	if !p.Valid() {
		return ErrControlPorts
	}
	if token == "" {
		return nil
	}
	dest, err := ManagedHostPath()
	if err != nil {
		return err
	}
	return withNetworkCOM(func() error {
		live, err := findNetwork(token, currentProfiles)
		if errors.Is(err, ErrNetworkChanged) {
			return nil
		}
		if err != nil {
			return err
		}
		return p.withFirewall(func(rules *ole.IDispatch, exe string) error {
			if strings.EqualFold(exe, dest) {
				return nil
			}
			list, err := readLANRules(rules)
			if err != nil {
				return err
			}
			defer list.release()
			plan, err := planLANRules(list, p.rules(exe, live))
			if err != nil || !plan.ready() {
				return nil
			}
			return configureLAN(token, currentProfiles, func(fresh LANProfile) error {
				return installRules(rules, p.rules(dest, fresh))
			})
		})
	})
}

// The elevated helper never accepts an interface, address or profile mask
// from the caller. Derive all three from the selected, still-live network.
func configureLAN(token string, read func() ([]LANProfile, error), firewall func(LANProfile) error) error {
	profile, err := findNetwork(token, read)
	if err != nil {
		return err
	}
	if err := firewall(profile); err != nil {
		return err
	}
	_, err = findNetwork(token, read)
	return err
}

type lanRule struct {
	name, legacy, program, port string
	protocol                    int32
	adapter, remote, token      string
	profile                     int32
}

const ruleDescription = "AirPane LAN v2 / "

func (p LANPorts) rules(exe string, profile LANProfile) []lanRule {
	mask := map[string]int32{"domain": 1, "private": 2, "public": 4}[profile.Category]
	remote := subnetList(profile.Nets)
	if !p.Valid() || mask == 0 || remote == "" || profile.Adapter == "" || profile.Token == "" {
		return nil
	}
	// A display name is not a unique Windows rule ID. Keep new rules in a
	// separate namespace per executable, stable across DHCP and port changes.
	pathID := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(exe))))
	makeRule := func(legacy string, port int, proto int32) lanRule {
		name := fmt.Sprintf("%s (LAN %x)", legacy, pathID[:8])
		return lanRule{name: name, legacy: legacy, program: exe, port: strconv.Itoa(port), protocol: proto,
			adapter: profile.Adapter, remote: remote, token: profile.Token, profile: mask}
	}
	return []lanRule{
		makeRule("AirPane Host TCP", p.TCP, 6),
		makeRule("AirPane Host UDP Discover", p.Discovery, 17),
		makeRule("AirPane Host WebRTC", p.Media, 17),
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

func (p LANPorts) withFirewall(fn func(*ole.IDispatch, string) error) error {
	if !p.Valid() {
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
	return fn(rules.ToIDispatch(), exe)
}

// Only the selected category, network, interface and subnet are eligible.
// A rule installed for a different Wi-Fi network must not signal readiness.
func (r lanRule) properties() []struct {
	name  string
	value any
} {
	return []struct {
		name  string
		value any
	}{
		{"Name", r.name}, {"ApplicationName", r.program}, {"Protocol", r.protocol},
		{"Description", ruleDescription + r.token},
		{"LocalPorts", r.port}, {"RemoteAddresses", r.remote}, {"Profiles", r.profile},
		{"Direction", int32(1)}, {"Action", int32(1)}, {"Enabled", true},
	}
}

func (r lanRule) matches(obj *ole.IDispatch) bool {
	for _, prop := range r.properties() {
		value := ruleValue(obj, prop.name)
		if prop.name == "RemoteAddresses" {
			got, ok := value.(string)
			if !ok || !sameSubnets(got, r.remote) {
				return false
			}
		} else if s, ok := prop.value.(string); ok {
			got, ok := value.(string)
			if !ok || !strings.EqualFold(got, s) {
				return false
			}
		} else if value != prop.value {
			return false
		}
	}
	return ruleHasInterface(obj, r.adapter)
}

func sameSubnets(a, b string) bool {
	normalize := func(value string) []string {
		list := strings.Split(strings.ToLower(value), ",")
		for i := range list {
			list[i] = strings.TrimSpace(list[i])
		}
		slices.Sort(list)
		return list
	}
	return slices.Equal(normalize(a), normalize(b))
}

func (r lanRule) build() (*ole.IDispatch, error) {
	obj, err := createDispatch("HNetCfg.FWRule")
	if err != nil {
		return nil, err
	}
	if err := r.configure(obj, false); err != nil {
		obj.Release()
		return nil, err
	}
	return obj, nil
}

func setRuleProperty(obj *ole.IDispatch, name string, value any) error {
	v, err := obj.PutProperty(name, value)
	if err != nil {
		return fmt.Errorf("设置 %s: %w", name, err)
	}
	v.Clear()
	return nil
}

// An attached rule takes effect after each property assignment. Keep it
// disabled until the adapter, subnet, ports and profile have all been set.
func (r lanRule) configure(obj *ole.IDispatch, attached bool) error {
	for _, prop := range r.properties() {
		if prop.name == "Enabled" || (attached && ruleValue(obj, prop.name) == prop.value) {
			continue
		}
		if err := setRuleProperty(obj, prop.name, prop.value); err != nil {
			return err
		}
	}
	if err := setRuleInterface(obj, r.adapter); err != nil {
		return fmt.Errorf("无法限定 AirPane 网卡: %w", err)
	}
	return setRuleProperty(obj, "Enabled", true)
}
