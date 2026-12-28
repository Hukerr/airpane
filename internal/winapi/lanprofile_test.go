//go:build windows

package winapi

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestLANProfileIdentity(t *testing.T) {
	nic := windows.GUID{Data1: 1}
	first, second := windows.GUID{Data1: 2}, windows.GUID{Data1: 3}
	p, ok := profileFor(first, nic, "Home", "Wi-Fi", 0)
	if !ok || p.Category != "public" || len(p.Token) != 64 {
		t.Fatalf("invalid profile %+v", p)
	}
	other, _ := profileFor(second, nic, "Home", "Wi-Fi", 0)
	renamed, _ := profileFor(first, nic, "Cafe", "Wi-Fi", 0)
	changed, _ := profileFor(first, nic, "Home", "Wi-Fi", 1)
	for _, different := range []LANProfile{other, renamed, changed} {
		if p.Token == different.Token {
			t.Fatal("stale network consent was reused")
		}
	}
	access := LANAccess{FirewallReady: true, Networks: []LANProfile{other, p}}
	if access.readyFor(p) {
		t.Fatal("public network reported as ready")
	}
	otherPrivate, _ := profileFor(second, nic, "Home", "Wi-Fi", 1)
	access.Networks = []LANProfile{otherPrivate}
	if access.readyFor(p) {
		t.Fatal("different network reported as ready")
	}
	access.Networks = []LANProfile{changed}
	if !access.readyFor(p) || !access.readyFor(changed) {
		t.Fatal("selected network was not recognized")
	}
	access.FirewallReady = false
	if access.readyFor(p) {
		t.Fatal("network ready without firewall rules")
	}
	if _, ok := profileFor(first, nic, "Home", "Wi-Fi", 3); ok {
		t.Fatal("unknown network category")
	}
}

func TestReadLANProfiles(t *testing.T) {
	// Smoke test for native COM layouts. Never change the machine running the test.
	var n int
	err := withNetworkCOM(func() error {
		return visitProfiles(func(p LANProfile, _ func() error) error {
			n++
			t.Logf("physical LAN %d, category=%s", n, p.Category)
			return nil
		})
	})
	if err != nil {
		t.Fatalf("read Windows LAN profiles: %v", err)
	}
	t.Logf("connected physical LANs: %d", n)
	access, err := (LANPorts{9477, 9478, 9479}).Inspect()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("found %d networks, current executable configured: %v", len(access.Networks), access.FirewallReady)
}

func TestLANFirewallRuleProperties(t *testing.T) {
	// Only create detached COM rule objects. No rule is added to the system.
	err := withNetworkCOM(func() error {
		for _, media := range []int{9479, 0} {
			specs := (LANPorts{9477, 9478, media}).rules(`C:\Test\AirPane.exe`)
			for _, r := range specs {
				obj, err := r.build()
				if err != nil {
					return err
				}
				defer obj.Release()
				if !r.matches(obj) {
					t.Errorf("rule not recognized: %+v", r)
				}
				other := r
				other.program = `C:\Other\AirPane.exe`
				if other.matches(obj) {
					t.Fatal("accepted rule for a different executable")
				}
				for _, prop := range []struct {
					key      string
					expected any
				}{
					{"Profiles", int32(3)}, {"RemoteAddresses", "LocalSubnet"}, {"Enabled", true}, {"Action", int32(1)}, {"Direction", int32(1)},
				} {
					got, err := obj.GetProperty(prop.key)
					if err != nil {
						return err
					}
					if got.Value() != prop.expected {
						t.Errorf("%s got %v, want %v", prop.key, got.Value(), prop.expected)
					}
					got.Clear()
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfigureLAN(t *testing.T) {
	failed := errors.New("permission denied")
	for _, tc := range []struct {
		name, category, selected               string
		switched, firewallFailed, policyFailed bool
		wantFirewall, wantPrivate              int
		wantErr                                error
	}{
		{"consent", "public", "A", false, false, false, 1, 1, nil},
		{"private", "private", "A", false, false, false, 1, 0, nil},
		{"domain", "domain", "A", false, false, false, 1, 0, nil},
		{"empty", "public", "", false, false, false, 0, 0, ErrNetworkChanged},
		{"changed during UAC", "public", "X", false, false, false, 0, 0, ErrNetworkChanged},
		{"changed after firewall", "public", "A", true, false, false, 1, 0, ErrNetworkChanged},
		{"firewall failure", "public", "A", false, true, false, 1, 0, failed},
		{"group policy", "public", "A", false, false, true, 1, 1, ErrNetworkPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var firewall, changes int
			enumerate := func(visit profileVisitor) error {
				if err := visit(LANProfile{Token: "B", Category: "public"}, func() error {
					t.Fatal("touched an unselected network")
					return nil
				}); err != nil {
					return err
				}
				if tc.switched && firewall > 0 {
					return nil
				}
				return visit(LANProfile{Token: "A", Category: tc.category}, func() error {
					if firewall == 0 {
						t.Fatal("changed profile before firewall was ready")
					}
					changes++
					if tc.policyFailed {
						return failed
					}
					return nil
				})
			}
			err := configureLAN(tc.selected, enumerate, func() error {
				firewall++
				if tc.firewallFailed {
					return failed
				}
				return nil
			})
			if !errors.Is(err, tc.wantErr) || changes != tc.wantPrivate || firewall != tc.wantFirewall {
				t.Fatalf("err=%v changes=%d firewall=%d", err, changes, firewall)
			}
		})
	}
}
