// Package breadpkg holds the data that ships inside the breadpkg tool.
package breadpkg

import _ "embed"

// Targets is targets.json, the readers, firmware and policies breadpkg knows about.
//
//go:embed targets.json
var Targets []byte
