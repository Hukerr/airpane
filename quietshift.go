// Package airpane embeds the release trust anchor in the single-file Windows app.
package airpane

import _ "embed"

//go:embed quietshift.auto.json
var QuietShiftConfig string
