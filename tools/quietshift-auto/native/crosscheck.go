package quietshift

import "context"

// CrossCheck runs the installed JS decoder once over the exact bytes that Go
// verified. It cannot authorize a component, reset history or poll either feed.
func (s *ComponentSet) CrossCheck(ctx context.Context, dir string) error {
	if s == nil || s.digest == "" || sum(s.raw) != s.digest {
		return ErrIntegrity
	}
	var out struct {
		Format, ID, Digest, Entry, Catalog string
		Version                            uint64
	}
	if e := invoke(ctx, dir, []string{"components", "verify", "--stdin"}, s.raw, &out); e != nil {
		return e
	}
	if out.Format != "quietshift/component-check/1" || out.ID != s.trust.id || out.Digest != s.digest || out.Version != s.revision ||
		out.Entry != s.entry || out.Catalog != s.catalog {
		return ErrIntegrity
	}
	return nil
}
