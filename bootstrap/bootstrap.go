// Package bootstrap holds the shell scripts havnr runs on a managed host, and is
// their single source: the connect.sh served by Havnr Cloud is assembled from
// the same *.sh files.
package bootstrap

import (
	_ "embed"
	"fmt"
	"strings"
)

// DefaultCoreImage is the published havnr-core image every node runs. It must match
// the image havnr-core upgrades itself to and the one connect.sh starts.
const DefaultCoreImage = "ghcr.io/havnr/havnr-core:latest"

// SocketPath is where havnr-core always serves its admin API.
const SocketPath = "/run/havnr/admin.sock"

//go:embed prepare-host.sh
var rawPrepareHostSh string

//go:embed start-core.sh
var rawStartCoreSh string

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ProvisionScript prepares the host and ensures the havnr-core Swarm service is running.
// Unless forceRecreate is set, start-core.sh leaves an already running havnr-core
// untouched, so clients never overwrite each other's node version.
func ProvisionScript(forceRecreate bool) string {
	force := "0"
	if forceRecreate {
		force = "1"
	}
	return fmt.Sprintf(
		"set -eu\n%s\nIMAGE=%s\nFORCE_RECREATE=%s\n%s",
		rawPrepareHostSh,
		shQuote(DefaultCoreImage),
		force,
		rawStartCoreSh,
	)
}
