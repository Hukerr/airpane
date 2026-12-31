//go:build windows

package qsbridge

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"

	"airpane/internal/qsnative"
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

// VerifySet uses AirPane's bounded ordinary-token runner for both checks.
// Neither an elevated process nor an independent supervisor executes SDK code.
// This command has no install, launch, machine-role or SDK-refresh capability.
func VerifySet(ctx context.Context, current, previous []byte, appID string, set *qsnative.Set) error {
	if set == nil || len(current) <= 64 || len(current) > 16<<20 || len(previous) > 16<<20 {
		return ErrConflict
	}
	// The installed decoder and currently confirmed SDK must agree with
	// each other and with the exact pair verified by the generated adapter.
	var review struct {
		Format, ID, Digest, Entry, Catalog, SDK string
		Version                                 uint64
	}
	if err := invoke(ctx, []string{"components", "verify", "--stdin"}, current, &review); err != nil {
		return err
	}
	if review.Format != "quietshift/component-check/1" || review.ID != appID || review.Version != set.Version() ||
		review.Digest != set.Digest() || review.Entry != set.Entry() || review.Catalog != set.Catalog() || !versionOK(review.SDK) {
		return ErrConflict
	}

	// Preserve the previous-generation and role checks in the fixed adapter.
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
	if result.Format != "airpane/components/1" || result.Version != int64(set.Version()) || result.Digest != hex.EncodeToString(a[:]) || result.Previous != hex.EncodeToString(b[:]) {
		return ErrConflict
	}
	return nil
}
