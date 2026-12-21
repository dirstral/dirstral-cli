// Package demo bundles the same runner and synthetic data used in source checkouts.
package demo

import "embed"

// Files contains the complete local demo, with no user configuration or credentials.
//
//go:embed run.py archives.json
var Files embed.FS
