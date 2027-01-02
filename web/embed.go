// SPDX-License-Identifier: AGPL-3.0-only

// Package web embeds the PlayOS Store player portal served by marketplaced.
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.html notfound.html sw.js assets i18n
var assets embed.FS

// FS returns the embedded portal files.
func FS() fs.FS { return assets }
