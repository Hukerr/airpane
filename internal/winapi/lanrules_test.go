//go:build windows

package winapi

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-ole/go-ole"
)

// Detached HNetCfg.FWRule objects have real Windows property behavior, but
// none of the test rules are ever attached to the system's firewall.
func (list lanRuleList) insert(obj *ole.IDispatch) error {
	key := strings.ToLower(ruleValue(obj, "Name").(string))
	obj.AddRef()
	list[key] = append(list[key], obj)
	return nil
}

func (list lanRuleList) snapshot() (lanRuleList, error) {
	copy := make(lanRuleList)
	for _, group := range list {
		for _, obj := range group {
			copy.insert(obj)
		}
	}
	return copy, nil
}

func (list lanRuleList) fixture(t *testing.T, pairs ...any) *ole.IDispatch {
	t.Helper()
	obj, err := createDispatch("HNetCfg.FWRule")
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Release()
	for i := 0; i < len(pairs); i += 2 {
		if err := setRuleProperty(obj, pairs[i].(string), pairs[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	list.insert(obj)
	return obj
}

func (list lanRuleList) oldAllow(t *testing.T, r lanRule) *ole.IDispatch {
	t.Helper()
	return list.fixture(t, "Name", r.legacy, "ApplicationName", r.program, "Protocol", r.protocol,
		"LocalPorts", r.port, "RemoteAddresses", "LocalSubnet", "Profiles", int32(3),
		"Direction", int32(1), "Action", int32(1), "Enabled", true)
}

func (list lanRuleList) checkReady(t *testing.T, wanted []lanRule) {
	t.Helper()
	plan, err := planLANRules(list, wanted)
	if err != nil || !plan.ready() {
		t.Fatalf("not ready: changes=%d retire=%d err=%v", len(plan.changes), len(plan.retire), err)
	}
}

func TestLANFirewallRuleMigration(t *testing.T) {
	ports := LANPorts{9477, 9478, 9479}
	nic := firewallTestAdapter(t)
	p := LANProfile{Category: "private", Adapter: nic.name, Nets: nic.nets, Token: strings.Repeat("1", 64)}
	const exe = `C:\Test\AirPane.exe`
	wanted := ports.rules(exe, p)
	for _, reverse := range []bool{false, true} {
		name := "legacy first"
		if reverse {
			name = "scoped first"
		}
		t.Run(name, func(t *testing.T) {
			err := withNetworkCOM(func() error {
				list := make(lanRuleList)
				defer list.release()
				var old, current []*ole.IDispatch
				for _, r := range wanted {
					// v1.2.1 used the legacy display name with the new scope.
					v121 := r
					v121.name = r.legacy
					obj, err := v121.build()
					if err != nil {
						return err
					}
					defer obj.Release()
					if reverse {
						list.insert(obj)
					}
					old = append(old, list.oldAllow(t, r))
					if !reverse {
						list.insert(obj)
					}
					current = append(current, obj)
				}
				noAdd := func(*ole.IDispatch) error { return errors.New("unexpected Add") }
				if err := applyLANRules(wanted, list.snapshot, noAdd); err != nil {
					return err
				}
				for i, obj := range old {
					if ruleValue(obj, "Enabled") != false || ruleValue(current[i], "Enabled") != true {
						t.Fatal("kept the wrong entry")
					}
				}
				list.checkReady(t, wanted)
				return applyLANRules(wanted, list.snapshot, noAdd)
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("older netsh and unrelated rules", func(t *testing.T) {
		err := withNetworkCOM(func() error {
			list := make(lanRuleList)
			defer list.release()
			portOnly := list.fixture(t, "Name", wanted[0].legacy, "Protocol", int32(6), "LocalPorts", "9477", "Action", int32(1), "Enabled", true)
			allProtocols := list.fixture(t, "Name", wanted[2].legacy, "ApplicationName", exe, "Action", int32(1), "Enabled", true)
			other := wanted[0]
			other.program = `C:\Old\AirPane.exe`
			foreign := list.oldAllow(t, other)
			custom := list.oldAllow(t, wanted[1])
			if err := setRuleProperty(custom, "Description", "operator managed"); err != nil {
				return err
			}
			if err := applyLANRules(wanted, list.snapshot, list.insert); err != nil {
				return err
			}
			list.checkReady(t, wanted)
			for _, obj := range []*ole.IDispatch{portOnly, allProtocols, foreign, custom} {
				if ruleValue(obj, "Enabled") != true {
					t.Fatal("disabled unowned entry")
				}
			}
			// A port and network switch must update attached entries in place.
			p2 := p
			p2.Category, p2.Token = "public", strings.Repeat("2", 64)
			next := LANPorts{9480, 9478, 9481}.rules(exe, p2)
			noAdd := func(*ole.IDispatch) error { return errors.New("duplicate added on switch") }
			if err := applyLANRules(next, list.snapshot, noAdd); err != nil {
				return err
			}
			list.checkReady(t, next)
			if err := applyLANRules(wanted, list.snapshot, noAdd); err != nil {
				return err
			}
			list.checkReady(t, wanted)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("partial write followed by retry", func(t *testing.T) {
		err := withNetworkCOM(func() error {
			list := make(lanRuleList)
			defer list.release()
			old := list.oldAllow(t, wanted[0])
			adding := 0
			err := applyLANRules(wanted, list.snapshot, func(obj *ole.IDispatch) error {
				adding++
				if adding == 2 {
					return nil
				} // Windows accepted but did not persist it.
				return list.insert(obj)
			})
			if err == nil || ruleValue(old, "Enabled") != true {
				t.Fatal("retired before verifying replacements")
			}
			var missing int
			err = applyLANRules(wanted, list.snapshot, func(obj *ole.IDispatch) error {
				missing++
				return list.insert(obj)
			})
			if err != nil {
				return err
			}
			if missing != 1 || ruleValue(old, "Enabled") != false {
				t.Fatal("did not resume the partial migration")
			}
			list.checkReady(t, wanted)
			// A second exact rule may also have been created by an older updater.
			duplicate, err := wanted[0].build()
			if err != nil {
				return err
			}
			defer duplicate.Release()
			list.insert(duplicate)
			if err := applyLANRules(wanted, list.snapshot, list.insert); err != nil {
				return err
			}
			list.checkReady(t, wanted)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("admin block and namespace collision", func(t *testing.T) {
		err := withNetworkCOM(func() error {
			for _, name := range []string{wanted[2].legacy, wanted[2].name} {
				list := make(lanRuleList)
				defer list.release()
				old := list.oldAllow(t, wanted[0])
				action := int32(0)
				if name == wanted[2].name {
					action = 1
				}
				collision := list.fixture(t, "Name", name, "ApplicationName", `C:\Other.exe`, "Action", action, "Enabled", true)
				written := false
				err := applyLANRules(wanted, list.snapshot, func(*ole.IDispatch) error { written = true; return nil })
				if !errors.Is(err, ErrRuleConflict) || !strings.Contains(err.Error(), name) || written || ruleValue(old, "Enabled") != true || ruleValue(collision, "Action") != action {
					t.Fatal("did not refuse conflicting policy before writes")
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
