//go:build !quietshift

package airpane

import _ "embed"

//go:embed tools/quietshift-auto/package.json
var QuietShiftBaseline string

// An ordinary go build remains self-contained and never starts an updater.
const BridgeArchive = ""
