//go:build windows

package qsbridge

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

const NodeVersion = "24.22.3"

// Probe runs only the embedded, hash-verified package, without a network
// request or a dependency on a downloaded SDK runtime or its cache.
func Probe(ctx context.Context, appID string) error {
	var result struct{ Format, Version, Node, ID string }
	if err := invokeScript(ctx, "component-check.cjs", []string{"probe"}, nil, &result); err != nil {
		return err
	}
	if result.Format != "airpane/bridge/1" || result.Version != bundled || result.Node != NodeVersion || result.ID != appID {
		return ErrConflict
	}
	return nil
}

// VerifySet asks the fixed v1 component verifier to check both signatures,
// the complete dependency graph and immutable per-version component identity.
// This command has no install, launch, machine-role or SDK-refresh capability.
func VerifySet(ctx context.Context, current, previous []byte, version int64) error {
	if len(current) <= 64 || len(current) > 16<<20 || len(previous) > 16<<20 {
		return ErrConflict
	}
	input := make([]byte, 4, 4+len(current)+len(previous))
	binary.LittleEndian.PutUint32(input, uint32(len(current)))
	input = append(append(input, current...), previous...)
	var result struct {
		Format, Digest, Previous string
		Version                  int64
	}
	if err := invokeScript(ctx, "component-check.cjs", []string{"verify"}, input, &result); err != nil {
		return err
	}
	a, b := sha256.Sum256(current), sha256.Sum256(previous)
	if result.Format != "airpane/components/1" || result.Version != version || result.Digest != hex.EncodeToString(a[:]) || result.Previous != hex.EncodeToString(b[:]) {
		return ErrConflict
	}
	return nil
}
