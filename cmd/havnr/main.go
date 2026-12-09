package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/havnr/havnr-cli/internal/cli"
)

// devVersion is the placeholder used when no version is injected at build time.
const devVersion = "0.0.0-dev"

// version is injected at build time: -ldflags "-X main.version=X.Y.Z".
var version = devVersion

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cli.Version = resolveVersion(version, debug.ReadBuildInfo)
	os.Exit(cli.Run(ctx, os.Args[1:], cli.IO{}))
}

// resolveVersion prefers the -ldflags value. Without one (for example after
// `go install github.com/havnr/havnr-cli/cmd/havnr@vX.Y.Z`) it falls back to the
// module version recorded in the binary's build info.
func resolveVersion(injected string, readBuildInfo func() (*debug.BuildInfo, bool)) string {
	if injected != devVersion {
		return injected
	}
	if info, ok := readBuildInfo(); ok && info != nil {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return strings.TrimPrefix(v, "v")
		}
	}
	return injected
}
