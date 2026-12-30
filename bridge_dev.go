//go:build !quietshift

package airpane

// An ordinary go build remains self-contained and never starts an updater.
const BridgeArchive = ""
