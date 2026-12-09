# Changelog

## 1.0.0

First stable release. Commands, flags, and the proxy security model are unchanged from 0.3.0.

- Commands report failures through one consistent `error: ...` path; aborting an interactive prompt still exits cleanly with status 0.
- Simpler streaming of remote `havnr init` / `havnr link` setup output.

## 0.3.0

First open-source release of the `havnr` CLI.

- Stateless SSH connector: pick a host interactively from `~/.ssh/config` or pass `havnr [ssh-target]` directly; zero local config files, server registry, or stored private keys.
- `havnr init [ssh-target] [--force]`: preflight checks, automatic Docker Engine and Swarm setup across Ubuntu/Debian/RHEL/Amazon Linux 2023/Alpine, and health-checked `havnr-core` provisioning (`--force` recreates the service).
- Local loopback proxy on `127.0.0.1:7799` (auto-incrementing if busy) tunneling `/run/havnr/admin.sock` over a `0600` local Unix socket inside a verified `0700` owner-only control directory, serving the server's built-in web dashboard and `/mcp` with loopback `Host` validation (DNS-rebinding protection) and same-origin `Origin` checks. Reachable remotely via `ssh -L 7799:127.0.0.1:7799 <host>`.
- `havnr mcp <ssh-target>`: stateless MCP stdio-to-HTTP JSON-RPC 2.0 bridge for Claude Code, Codex, OpenCode, Cursor, and other MCP clients.
- `havnr link <ssh-target> <hvne_...|->`: initializes `havnr-core` automatically if not yet installed and links the server to Havnr Cloud using a single-use enrollment token (or `-` from standard input).
- Release archives for macOS and Linux (`amd64` and `arm64`) ship with GitHub build-provenance attestations and Homebrew tap updates (`havnr/tap/havnr`).
