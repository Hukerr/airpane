//go:build windows && quietshift

// Package qsnative selects the official adapter. A release must import the
// same fresh tools prepare output as the bundled bridge. No launcher lives here.
package qsnative

import (
	qs "airpane/dist/qsbuild"
	"airpane/dist/qsbuild/acl"
)

const Version = qs.AirPaneBridgeVersion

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
