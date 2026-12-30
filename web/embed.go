// Package web embeds the browser interface into the Wi-Fi Drop binary so the
// application ships as a single executable.
package web

import "embed"

// assets holds the static frontend. Keep this list in sync with the files in
// this directory; only the files named here are compiled into the binary.
//
//go:embed index.html style.css app.js favicon.svg
var assets embed.FS

// FS returns the embedded frontend files, rooted at the web directory.
func FS() embed.FS { return assets }
