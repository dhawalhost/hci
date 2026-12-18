// Package version says which release a program belongs to. The image build sets
// Version from the git tag (v0.3.1); a plain `go build` reports "dev".
package version

import "runtime/debug"

// Version is set at build time: -ldflags "-X github.com/dhawalhost/hci/internal/version.Version=v0.3.1".
var Version = "dev"

// Commit is the git commit the binary was built from, or "" when unknown.
func Commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}

// String is "v0.3.1" or "v0.3.1 (a1b2c3d)".
func String() string {
	if c := Commit(); len(c) >= 7 {
		return Version + " (" + c[:7] + ")"
	}
	return Version
}
