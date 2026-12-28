//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

func (p LANPorts) valid() bool {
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
			for _, profile := range profiles {
				profile.Ready = rulesReady(rules, p.rules(exe, profile))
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
	if !p.valid() {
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

var ErrRuleConflict = errors.New("检测到重名或来源不明的 AirPane 防火墙规则，已停止配置。请管理员核对后重试")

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
	name, program, port    string
	protocol               int32
	adapter, remote, token string
	profile                int32
}

const ruleDescription = "AirPane LAN v2 / "

// Previous releases may have been recycled already, including browser copies
// with a numeric suffix. A similarly named third-party executable is not ours.
var previousAppName = regexp.MustCompile(`(?i)^airpane(-v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)(\.?[0-9]+)?)?)?( ?\([0-9]+\))?\.exe$`)

func (p LANPorts) rules(exe string, profile LANProfile) []lanRule {
	mask := map[string]int32{"domain": 1, "private": 2, "public": 4}[profile.Category]
	remote := subnetList(profile.Nets)
	if !p.valid() || mask == 0 || remote == "" || profile.Adapter == "" || profile.Token == "" {
		return nil
	}
	makeRule := func(name string, port int, proto int32) lanRule {
		return lanRule{name: name, program: exe, port: strconv.Itoa(port), protocol: proto,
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
		v, err := obj.GetProperty(prop.name)
		if err != nil {
			return false
		}
		value := v.Value()
		v.Clear()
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

func rulesReady(rules *ole.IDispatch, wanted []lanRule) bool {
	if len(wanted) != 3 {
		return false
	}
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
	if err := setRuleInterface(obj, r.adapter); err != nil {
		obj.Release()
		return nil, fmt.Errorf("无法限定 AirPane 网卡: %w", err)
	}
	return obj, nil
}

// A rule name alone is not proof of ownership. Check every matching entry
// before writes, including duplicates created outside AirPane.
func (r lanRule) owns(obj *ole.IDispatch) bool {
	prop := func(key string) any {
		v, err := obj.GetProperty(key)
		if err != nil {
			return nil
		}
		defer v.Clear()
		return v.Value()
	}
	program, _ := prop("ApplicationName").(string)
	if !filepath.IsAbs(program) || prop("Name") != r.name || prop("Protocol") != r.protocol ||
		prop("Direction") != int32(1) || prop("Action") != int32(1) {
		return false
	}
	desc, ok := prop("Description").(string)
	if !ok {
		return false
	}
	if !strings.EqualFold(program, r.program) && !previousAppName.MatchString(filepath.Base(program)) {
		return false
	}
	if token, marked := strings.CutPrefix(desc, ruleDescription); marked {
		return len(token) == 64 && strings.Trim(token, "0123456789abcdef") == ""
	}
	// v1.1 and v1.2 rules did not carry the ownership marker.
	return desc == "" && prop("Profiles") == int32(3) && prop("RemoteAddresses") == "LocalSubnet"
}

func checkRuleOwners(rules *ole.IDispatch, wanted []lanRule) error {
	seen := map[string]bool{}
	return oleutil.ForEach(rules, func(item *ole.VARIANT) error {
		defer item.Clear()
		obj := item.ToIDispatch()
		if obj == nil {
			return errors.New("无法核对防火墙规则")
		}
		name, err := obj.GetProperty("Name")
		if err != nil {
			return err
		}
		defer name.Clear()
		for _, r := range wanted {
			if !strings.EqualFold(name.ToString(), r.name) {
				continue
			}
			if seen[r.name] || !r.owns(obj) {
				return fmt.Errorf("%s: %w", r.name, ErrRuleConflict)
			}
			seen[r.name] = true
		}
		return nil
	})
}

func installRules(rules *ole.IDispatch, wanted []lanRule) error {
	if len(wanted) != 3 {
		return errors.New("未取得完整的 AirPane 网络范围和监听端口")
	}
	if rulesReady(rules, wanted) {
		return nil
	}
	if err := checkRuleOwners(rules, wanted); err != nil {
		return err
	}
	// Check all properties on detached COM objects before writing any rule.
	var pending []*ole.IDispatch
	for _, r := range wanted {
		obj, err := r.build()
		if err != nil {
			return err
		}
		defer obj.Release()
		if !r.matches(obj) {
			return errors.New("无法确认 AirPane 防火墙规则的访问范围")
		}
		pending = append(pending, obj)
	}
	for _, obj := range pending {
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
