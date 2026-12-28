//go:build windows

package winapi

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"

	"airpane/internal/lan"
)

func testAdapter(ip string) physicalAdapter {
	nic := physicalAdapter{name: "Wi-Fi", index: 8}
	nic.nets = lan.Networks{{Name: nic.name, Network: &net.IPNet{IP: net.ParseIP(ip).To4(), Mask: net.CIDRMask(24, 32)}}}
	return nic
}

func TestLANProfileIdentity(t *testing.T) {
	id, adapter := windows.GUID{Data1: 1}, windows.GUID{Data1: 2}
	nic := testAdapter("192.168.77.8")
	p, ok := profileFor(id, adapter, "Home", nic, 0)
	if !ok || p.Category != "public" || len(p.Token) != 64 {
		t.Fatal("invalid profile")
	}
	other, _ := profileFor(windows.GUID{Data1: 3}, adapter, "Home", nic, 0)
	renamed, _ := profileFor(id, adapter, "Cafe", nic, 0)
	changed, _ := profileFor(id, adapter, "Home", nic, 1)
	moved, _ := profileFor(id, windows.GUID{Data1: 4}, "Home", nic, 0)
	subnet, _ := profileFor(id, adapter, "Home", testAdapter("192.168.78.8"), 0)
	for _, alt := range []LANProfile{other, renamed, changed, moved, subnet} {
		if p.Token == alt.Token {
			t.Fatal("stale network consent was reused")
		}
	}
	dhcp, _ := profileFor(id, adapter, "Home", testAdapter("192.168.77.9"), 0)
	if dhcp.Token != p.Token {
		t.Fatal("lease renewal invalidated consent on the same network")
	}
	if _, ok := profileFor(id, adapter, "Home", nic, 3); ok {
		t.Fatal("unknown category")
	}
	if _, ok := profileFor(id, adapter, "Home", physicalAdapter{}, 0); ok {
		t.Fatal("accepted missing subnet")
	}
	if _, err := ApprovedLAN(""); !errors.Is(err, ErrNetworkChanged) {
		t.Fatal("empty approval")
	}
}

func TestReadLANProfiles(t *testing.T) {
	// Only reads NLM and firewall policy. Works offline and on CI VMs.
	ports := LANPorts{TCP: 9477, Discovery: 9478, Media: 9479}
	access, err := ports.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("found %d physical networks", len(access.Networks))
	for _, p := range access.Networks {
		live, err := ApprovedLAN(p.Token)
		if err != nil || live.Index != p.Index || len(live.Nets) == 0 {
			t.Fatalf("NLM lookup failed: %v", err)
		}
		if p.Ready {
			t.Error("recognized a rule for an unrelated executable")
		}
	}
	if len(access.Networks) > 0 {
		err := withNetworkCOM(func() error {
			return ports.withFirewall(func(rules *ole.IDispatch, exe string) error {
				list, err := readLANRules(rules)
				if err != nil {
					return err
				}
				defer list.release()
				plan, err := planLANRules(list, ports.rules(exe, access.Networks[0]))
				if errors.Is(err, ErrRuleConflict) {
					t.Log("local policy contains a conflicting rule")
					return nil
				}
				if err == nil && (len(plan.changes) != 3 || len(plan.retire) != 0) {
					t.Fatal("would alter another installation while configuring test binary")
				}
				return err
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Windows validates interface aliases. Use a real alias even on CI.
func firewallTestAdapter(t *testing.T) physicalAdapter {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) == 0 {
		t.Fatalf("missing adapter: %v", err)
	}
	nic := testAdapter("192.168.77.8")
	nic.name = interfaces[0].Name
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0 {
			nic.name = i.Name
			break
		}
	}
	return nic
}

func TestLANFirewallRuleProperties(t *testing.T) {
	// HNetCfg.FWRule only. No policy Add or Remove calls.
	err := withNetworkCOM(func() error {
		nic := firewallTestAdapter(t)
		nic.nets = append(nic.nets, lan.Interface{Network: &net.IPNet{IP: net.ParseIP("fd42:acab::4"), Mask: net.CIDRMask(64, 128)}})
		ports := LANPorts{TCP: 9477, Discovery: 9478, Media: 9479}
		const exe = "C:\\Test\\AirPane.exe"
		for category, mask := range []int32{4, 2, 1} {
			p, _ := profileFor(windows.GUID{Data1: 1}, windows.GUID{Data1: 2}, "Home", nic, uint32(category))
			specs := ports.rules(exe, p)
			if len(specs) != 3 {
				t.Fatal("missing rule")
			}
			for i, r := range specs {
				if r.profile != mask || r.adapter != nic.name || r.token != p.Token || r.program != exe ||
					r.remote != "192.168.77.0/255.255.255.0,fd42:acab::/64" || r.port != []string{"9477", "9478", "9479"}[i] ||
					r.protocol != []int32{6, 17, 17}[i] {
					t.Fatalf("incorrect rule scope for %s", r.name)
				}
				obj, err := r.build()
				if err != nil {
					return err
				}
				defer obj.Release()
				if !r.matches(obj) || !r.owns(obj) {
					t.Fatalf("Windows did not retain %s's exact scope", r.name)
				}
				for _, change := range []func(*lanRule){
					func(r *lanRule) { r.program = "C:\\Other\\AirPane.exe" },
					func(r *lanRule) { r.adapter += " 2" },
					func(r *lanRule) { r.profile = 7 },
					func(r *lanRule) { r.token = "other network" },
					func(r *lanRule) { r.remote = "LocalSubnet" },
					func(r *lanRule) { r.port = "*" },
				} {
					other := r
					change(&other)
					if other.matches(obj) {
						t.Fatal("accepted rule with changed scope")
					}
				}
			}
			unbound := ports
			unbound.Media = 0
			if len(unbound.rules(exe, p)) != 0 {
				t.Fatal("wildcard UDP allowed")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLANFirewallRuleOwnership(t *testing.T) {
	// Simulate a legacy allow rule and a third-party name collision without
	// ever attaching the objects to the machine's firewall policy.
	err := withNetworkCOM(func() error {
		rule := lanRule{name: "AirPane Host TCP (LAN test)", legacy: "AirPane Host TCP", program: `C:\Apps\AirPane.exe`, protocol: 6}
		obj, err := createDispatch("HNetCfg.FWRule")
		if err != nil {
			return err
		}
		defer obj.Release()
		put := func(key string, value any) {
			result, err := obj.PutProperty(key, value)
			if err != nil {
				t.Fatal(err)
			}
			result.Clear()
		}
		put("Name", rule.legacy)
		put("ApplicationName", `C:\Apps\Other.exe`)
		put("Protocol", rule.protocol)
		put("Direction", int32(1))
		put("LocalPorts", "9477")
		put("Action", int32(1))
		put("Profiles", int32(3))
		put("RemoteAddresses", "LocalSubnet")
		if rule.owns(obj) {
			t.Fatal("would replace a third-party firewall entry")
		}
		put("Description", ruleDescription+strings.Repeat("a", 64))
		if rule.owns(obj) {
			t.Fatal("an AirPane marker cannot transfer ownership of a third-party rule")
		}
		put("Description", "")
		put("ApplicationName", `C:\Old\AirPane-viewer.exe`)
		if rule.owns(obj) {
			t.Fatal("accepted a lookalike application")
		}
		for _, name := range []string{"AirPane.exe", "AirPane (1).exe", "AirPane-v1.2.1-beta.2.exe"} {
			put("ApplicationName", `C:\Old\`+name)
			if rule.owns(obj) {
				t.Fatalf("would change a different installation of %s", name)
			}
			same := rule
			same.program = `C:\Old\` + name
			if !same.owns(obj) {
				t.Fatalf("failed to recognize the program's own legacy rule for %s", name)
			}
		}
		put("ApplicationName", rule.program)
		put("Description", ruleDescription+strings.Repeat("x", 64))
		if rule.owns(obj) {
			t.Fatal("recognized malformed rule marker")
		}
		put("Description", "")
		put("Action", int32(0))
		if rule.owns(obj) {
			t.Fatal("would overwrite an administrator block rule")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfigureLAN(t *testing.T) {
	failed := errors.New("policy denied")
	for _, tc := range []struct {
		name, category, selected string
		switched, firewallFailed bool
		writes                   int
		wantErr                  error
	}{
		{"public", "public", "A", false, false, 1, nil},
		{"private", "private", "A", false, false, 1, nil},
		{"domain", "domain", "A", false, false, 1, nil},
		{"no confirmation", "public", "", false, false, 0, ErrNetworkChanged},
		{"changed during UAC", "public", "X", false, false, 0, ErrNetworkChanged},
		{"changed during firewall setup", "public", "A", true, false, 1, ErrNetworkChanged},
		{"firewall failure", "public", "A", false, true, 1, failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0
			read := func() ([]LANProfile, error) {
				profiles := []LANProfile{{Token: "B", Category: "private"}}
				if !tc.switched || writes == 0 {
					profiles = append(profiles, LANProfile{Token: "A", Category: tc.category})
				}
				return profiles, nil
			}
			err := configureLAN(tc.selected, read, func(p LANProfile) error {
				writes++
				if p.Token != "A" || p.Category != tc.category {
					t.Fatal("wrong network or changed category")
				}
				if tc.firewallFailed {
					return failed
				}
				return nil
			})
			if !errors.Is(err, tc.wantErr) || writes != tc.writes {
				t.Fatalf("got %v, %d firewall writes", err, writes)
			}
		})
	}
}
