// Package version holds the build version shared by runtime packages.
//
// The main package keeps a link-time-overridable variable for -ldflags
// "-X main.version=X.Y.Z" and calls Set once at startup. Internal packages
// read Get so ACP/MCP/user-agent metadata cannot drift from --version.
package version

import "strings"

// Default is used when no link-time override is provided.
const Default = "0.6.0"

var current = Default

// Set overrides the runtime version. An empty value keeps the current one.
func Set(v string) {
	v = strings.TrimSpace(v)
	if v != "" {
		current = v
	}
}

// Get returns the current build version.
func Get() string {
	return current
}
