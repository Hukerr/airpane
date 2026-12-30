//go:build quietshift

package airpane

import _ "embed"

//go:embed dist/qs-bridge.zip
var BridgeArchive string
