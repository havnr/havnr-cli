package ssh

// Minimal views of the havnr-core admin.sock API. The CLI is a proxy and
// bootstrapper, so it declares only the fields it reads; encoding/json ignores
// the rest, which keeps the CLI independent of core's full wire contract.

// CoreHealth is the subset of GET /api/node/health the CLI reads.
type CoreHealth struct {
	OK       bool   `json:"ok"`
	Version  string `json:"version"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
}

// UplinkStatus is the subset of the POST /api/node/uplink response the CLI prints.
type UplinkStatus struct {
	URL        string `json:"url,omitempty"`
	ServerID   string `json:"serverId,omitempty"`
	ServerName string `json:"serverName,omitempty"`
}

// SshHostEntry is one Host block parsed from ~/.ssh/config.
type SshHostEntry struct {
	Alias    string
	Hostname *string
	User     *string
	Port     *int
}
