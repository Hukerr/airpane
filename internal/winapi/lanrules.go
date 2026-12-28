//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// NetFwRules.Item can return any one of several rules with the same display
// name. Keep the enumerated objects so we never update or delete by name.
type lanRuleList map[string][]*ole.IDispatch

func (list lanRuleList) release() {
	for _, group := range list {
		for _, obj := range group {
			obj.Release()
		}
	}
}

func readLANRules(rules *ole.IDispatch) (lanRuleList, error) {
	list := make(lanRuleList)
	err := oleutil.ForEach(rules, func(item *ole.VARIANT) error {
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
		key := strings.ToLower(name.ToString())
		if strings.HasPrefix(key, "airpane host ") {
			obj.AddRef()
			list[key] = append(list[key], obj)
		}
		return nil
	})
	if err != nil {
		list.release()
		return nil, err
	}
	return list, nil
}

func ruleValue(obj *ole.IDispatch, key string) any {
	v, err := obj.GetProperty(key)
	if err != nil {
		return nil
	}
	defer v.Clear()
	return v.Value()
}

// An executable basename (even AirPane.exe) cannot establish ownership.
// Only touch allow rules for this exact file, never another installation.
func (r lanRule) owns(obj *ole.IDispatch) bool {
	program, _ := ruleValue(obj, "ApplicationName").(string)
	if !filepath.IsAbs(program) || !strings.EqualFold(program, r.program) ||
		ruleValue(obj, "Protocol") != r.protocol || ruleValue(obj, "Direction") != int32(1) ||
		ruleValue(obj, "Action") != int32(1) {
		return false
	}
	name, _ := ruleValue(obj, "Name").(string)
	desc, ok := ruleValue(obj, "Description").(string)
	if !ok || (name != r.name && name != r.legacy) || name == "" {
		return false
	}
	// Never claim rules customized for a service, traffic type or edge traversal.
	if ruleValue(obj, "LocalAddresses") != "*" || ruleValue(obj, "RemotePorts") != "*" ||
		ruleValue(obj, "InterfaceTypes") != "All" || ruleValue(obj, "EdgeTraversal") != false ||
		ruleValue(obj, "Grouping") != "" || ruleValue(obj, "ServiceName") != "" {
		return false
	}
	port, _ := ruleValue(obj, "LocalPorts").(string)
	n, err := strconv.ParseUint(port, 10, 16)
	singlePort := err == nil && n != 0
	if token, marked := strings.CutPrefix(desc, ruleDescription); marked {
		return singlePort && len(token) == 64 && strings.Trim(token, "0123456789abcdef") == ""
	}
	// v1.1 and v1.2 had no marker. Match their complete legacy scope.
	// Never claim older program-less netsh entries or custom rules.
	if name != r.legacy || desc != "" || ruleValue(obj, "Profiles") != int32(3) ||
		ruleValue(obj, "RemoteAddresses") != "LocalSubnet" {
		return false
	}
	interfaces, err := obj.GetProperty("Interfaces")
	if err != nil {
		return false
	}
	defer interfaces.Clear()
	return interfaces.VT == ole.VT_EMPTY && (singlePort || (r.legacy == "AirPane Host WebRTC" && port == "*"))
}

type lanRuleChange struct {
	rule     lanRule
	existing *ole.IDispatch
}

type lanRulePlan struct {
	changes []lanRuleChange
	retire  []*ole.IDispatch
}

func (plan lanRulePlan) ready() bool {
	return len(plan.changes) == 0 && len(plan.retire) == 0
}

// Inspect every candidate before making any change. A legacy name collision
// is harmless because newly added rules use the per-executable name.
func planLANRules(list lanRuleList, wanted []lanRule) (lanRulePlan, error) {
	var plan lanRulePlan
	if len(wanted) != 3 {
		return plan, errors.New("未取得完整的 AirPane 网络范围和监听端口")
	}
	for _, r := range wanted {
		var keep, update *ole.IDispatch
		var active []*ole.IDispatch
		for _, name := range []string{r.name, r.legacy} {
			for _, obj := range list[strings.ToLower(name)] {
				if !r.owns(obj) {
					// Never try to work around a block or overwrite a foreign
					// rule occupying the new, installation-specific name.
					action := ruleValue(obj, "Action")
					if action == int32(0) {
						return lanRulePlan{}, fmt.Errorf("检测到阻止规则「%s」。%w", name, ErrRuleConflict)
					}
					if name == r.name || action != int32(1) {
						return lanRulePlan{}, fmt.Errorf("无法确认规则「%s」的来源。%w", name, ErrRuleConflict)
					}
					continue
				}
				enabled, ok := ruleValue(obj, "Enabled").(bool)
				if !ok {
					return lanRulePlan{}, ErrRuleConflict
				}
				if enabled {
					active = append(active, obj)
				}
				candidate := r
				candidate.name = name
				if keep == nil && enabled && candidate.matches(obj) {
					keep = obj
				}
				if name == r.name && (update == nil || enabled) {
					update = obj
				}
			}
		}
		if keep == nil {
			plan.changes = append(plan.changes, lanRuleChange{r, update})
			keep = update
		}
		for _, obj := range active {
			if obj != keep {
				plan.retire = append(plan.retire, obj)
			}
		}
	}
	return plan, nil
}

// Each read returns owned COM references. Always preflight detached rule
// objects first, then read back the replacements before disabling duplicates.
func applyLANRules(wanted []lanRule, read func() (lanRuleList, error), add func(*ole.IDispatch) error) error {
	list, err := read()
	if err != nil {
		return err
	}
	defer list.release()
	plan, err := planLANRules(list, wanted)
	if err != nil || plan.ready() {
		return err
	}
	pending := make([]*ole.IDispatch, 0, len(plan.changes))
	for _, change := range plan.changes {
		obj, err := change.rule.build()
		if err != nil {
			return err
		}
		defer obj.Release()
		if !change.rule.matches(obj) {
			return errors.New("无法确认 AirPane 防火墙规则的访问范围")
		}
		pending = append(pending, obj)
	}
	for i, change := range plan.changes {
		if obj := change.existing; obj != nil {
			if err := setRuleProperty(obj, "Enabled", false); err != nil {
				return err
			}
			if err := change.rule.configure(obj, true); err != nil {
				return err
			}
		} else if err := add(pending[i]); err != nil {
			return err
		}
	}
	if len(plan.changes) > 0 {
		updated, err := read()
		if err != nil {
			return err
		}
		defer updated.release()
		plan, err = planLANRules(updated, wanted)
		if err != nil {
			return err
		}
		if len(plan.changes) > 0 {
			return errors.New("无法确认 Windows 已启用 AirPane 规则，已保留旧规则")
		}
	}
	for _, obj := range plan.retire {
		if err := setRuleProperty(obj, "Enabled", false); err != nil {
			return err
		}
	}
	return nil
}

func installRules(rules *ole.IDispatch, wanted []lanRule) error {
	return applyLANRules(wanted, func() (lanRuleList, error) {
		return readLANRules(rules)
	}, func(obj *ole.IDispatch) error {
		added, err := rules.CallMethod("Add", obj)
		if err != nil {
			return err
		}
		added.Clear()
		return nil
	})
}
