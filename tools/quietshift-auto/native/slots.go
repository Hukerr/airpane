package quietshift

import "context"

// MachineSlots implements MachineAdapter with the installed qs-gate and an
// application-owned controller for a fixed set of worker/service identities.
// Select and RestoreSlot receive ONLY an authorized catalog digest. The
// controller must independently authenticate the caller, validate the slot,
// enforce its own accepted predecessor and wait for readiness before returning.
// Empty digest on restore means the original installation without a slot.
// Observe measures live state and therefore does not receive expected values.
type MachineSlots struct {
	Trust       Trust
	Gate        FixedGate
	Required    map[string]Requirement
	Select      func(context.Context, string) error
	RestoreSlot func(context.Context, string) error
	Observe     func(context.Context) ([]MachineReceipt, error)
}

var _ MachineAdapter = (*MachineSlots)(nil)

func (a *MachineSlots) allowed(set *ComponentSet, restore bool) error {
	if a == nil || a.Select == nil || a.RestoreSlot == nil || a.Observe == nil || len(a.Trust.key) == 0 {
		return ErrAuthorization
	}
	if restore && set == nil {
		return nil
	}
	if set == nil || set.revision == 0 || set.trust.id != a.Trust.id || set.trust.target != a.Trust.target ||
		!a.Trust.key.Equal(set.trust.key) {
		return ErrAuthorization
	}
	// Do not silently remove a required role or authorize a new executable.
	// Recovery may need an older version that predates a new requirement.
	if !restore {
		if e := set.Require(a.Required); e != nil {
			return e
		}
	}
	for _, c := range set.components {
		if c.Scope != "machine" || !executable(c.Role) {
			continue
		}
		r, ok := a.Required[c.ID]
		if !ok || r.Scope != "machine" || r.Role != c.Role {
			return ErrAuthorization
		}
	}
	return nil
}
func (a *MachineSlots) Prepare(ctx context.Context, p ProtectedPayload) error {
	if err := a.allowed(p.set, false); err != nil {
		return err
	}
	return a.Gate.Prepare(ctx, p)
}
func (a *MachineSlots) slot(s *ComponentSet, restore bool) (string, error) {
	if err := a.allowed(s, restore); err != nil {
		return "", err
	}
	if s == nil || s.catalog == "" {
		return "", nil
	}
	if _, err := a.Gate.fixed(); err != nil {
		return "", err
	}
	if _, err := a.Gate.verifySlot(s); err != nil {
		return "", err
	}
	return s.catalog, nil
}
func (a *MachineSlots) Activate(ctx context.Context, g Generation) error {
	id, e := a.slot(g.Set, false)
	if e != nil || id == "" {
		return ErrAuthorization
	}
	return a.Select(ctx, id)
}
func (a *MachineSlots) Restore(ctx context.Context, g Generation) error {
	id, e := a.slot(g.Set, true)
	if e != nil {
		return e
	}
	return a.RestoreSlot(ctx, id)
}
func (a *MachineSlots) Probe(ctx context.Context, g Generation) ([]MachineReceipt, error) {
	if a == nil || a.Observe == nil {
		return nil, ErrHealth
	}
	receipts, e := a.Observe(ctx)
	if e != nil {
		return nil, e
	}
	if g.Set == nil {
		if len(receipts) != 0 {
			return nil, ErrHealth
		}
	} else if e = g.Set.VerifyReceipts(receipts); e != nil {
		return nil, e
	}
	return receipts, nil
}
