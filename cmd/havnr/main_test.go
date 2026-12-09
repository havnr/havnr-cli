package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	withModule := func(v string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: v}}, true
		}
	}
	noInfo := func() (*debug.BuildInfo, bool) { return nil, false }

	cases := []struct {
		name     string
		injected string
		read     func() (*debug.BuildInfo, bool)
		want     string
	}{
		{"ldflags wins", "1.2.3", withModule("v9.9.9"), "1.2.3"},
		{"go install module version", devVersion, withModule("v1.4.0"), "1.4.0"},
		{"prerelease module version", devVersion, withModule("v1.4.0-rc.1"), "1.4.0-rc.1"},
		{"devel build", devVersion, withModule("(devel)"), devVersion},
		{"empty module version", devVersion, withModule(""), devVersion},
		{"no build info", devVersion, noInfo, devVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveVersion(tc.injected, tc.read); got != tc.want {
				t.Fatalf("resolveVersion(%q) = %q, want %q", tc.injected, got, tc.want)
			}
		})
	}
}
