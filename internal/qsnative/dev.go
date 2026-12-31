//go:build windows && !quietshift

// Package qsnative selects the official adapter. A release must import the
// same fresh tools prepare output as the bundled bridge. No launcher lives here.
package qsnative

import (
	"airpane"
	qs "airpane/tools/quietshift-auto/native"
	"airpane/tools/quietshift-auto/native/acl"
	"encoding/json"
)

var Version = func() string {
	var pkg struct{ Version string }
	if err := json.Unmarshal([]byte(airpane.QuietShiftBaseline), &pkg); err != nil {
		panic(err)
	}
	return pkg.Version
}()

type Trust = qs.Trust
type Set = qs.ComponentSet
type Requirement = qs.Requirement

var (
	NewTrust     = qs.NewTrust
	Serial       = qs.Serial
	Compare      = qs.CompareComponents
	CheckService = acl.CheckService
	CheckACL     = acl.Check
)
