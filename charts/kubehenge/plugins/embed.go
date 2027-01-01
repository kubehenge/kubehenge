// Package plugins holds the plugin files a release bundles.
package plugins

import "embed"

//go:embed *.yaml
var Files embed.FS
