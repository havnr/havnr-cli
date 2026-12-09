<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo-dark.png">
    <img src="docs/images/logo-light.png" alt="Havnr" width="88">
  </picture>
</p>

<h1 align="center">havnr</h1>

<p align="center">
  <b>Your servers, your own deploy platform. One command away.</b><br>
  Pick any host from your <code>~/.ssh/config</code>, and get a full deploy dashboard for it on <code>localhost</code>.<br>
  No account, no config files, no open ports.
</p>

<p align="center">
  <a href="https://github.com/havnr/havnr-cli/releases"><img alt="Release" src="https://img.shields.io/github/v/release/havnr/havnr-cli?sort=semver"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
  <a href="https://havnr.dev/docs/"><img alt="Docs" src="https://img.shields.io/badge/docs-havnr.dev-orange"></a>
</p>

```sh
brew install havnr/tap/havnr
havnr
```

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.png">
  <img src="docs/images/dashboard-light.png" alt="The Havnr dashboard for a service: endpoint, active release, health, live CPU and memory, recent deployments and logs">
</picture>

## What you get

### 🚀 From a bare VPS to a deploy platform in one command

Point `havnr` at any Linux server you can SSH into (Ubuntu, Debian, Rocky/RHEL, Amazon Linux 2023, Alpine; x86_64 or arm64). It installs Docker if needed, starts Havnr, and opens the dashboard in your browser. Run it again tomorrow and it just connects, because servers that are already set up are left alone.

### 🔑 Works with the SSH you already have

No new login, no keys to upload. `havnr` reads your `~/.ssh/config`, so aliases, `ProxyJump`, custom ports and your SSH agent all work as they do today.

```text
$ havnr
Select SSH server (↑/↓ move, type filter or user@host, Enter connect, Esc quit)
 ❯ prod-eu-01 (deploy@203.0.113.10)
   staging (deploy@203.0.113.20 · port 2222)
   homelab (pi@192.168.1.50)

Connected: prod-eu-01 -> havnr-core v1.0.0 (prod-eu-01)
Dashboard: http://127.0.0.1:7799
```

### 🖥️ A full dashboard for your server, on localhost

Everything you'd expect from a hosted platform, running on hardware you own:

- **Deploy anything**: a GitHub repo (push to deploy), a Dockerfile, a Docker image, or a one-click app such as n8n, Ghost, Grafana, Vaultwarden or WordPress.
- **Databases in seconds**: Postgres, MySQL, MariaDB, MongoDB and Redis.
- **Domains with automatic HTTPS**: certificates are issued and renewed for you.
- **See what's happening**: live logs, CPU, memory, network and disk charts, alerts, and a terminal into any container, all in the browser.
- **Ship safely**: deployment history with one-click rollback, and secrets redacted from every log stream.
- **Sleep well**: scheduled, encrypted backups to any S3-compatible bucket, with selective restore.
- **Upgrade from the UI**: Havnr updates itself in place, and rolls itself back if the new version is unhealthy.

<table>
  <tr>
    <td><img src="docs/images/server.png" alt="Server overview: host metrics for CPU, memory, disk and network"></td>
    <td><img src="docs/images/metrics.png" alt="Service metrics: container CPU, memory, network and disk I/O"></td>
  </tr>
  <tr>
    <td align="center"><sub>Server overview</sub></td>
    <td align="center"><sub>Per-service metrics</sub></td>
  </tr>
</table>

### 🤖 Let your AI agent ship for you

Every server has a built-in MCP endpoint, and `havnr mcp` connects it to Claude Code, Codex, Cursor or any MCP client over your SSH connection:

```sh
claude mcp add prod -- havnr mcp prod-eu-01
```

```text
> ship fix-checkout to prod and tell me if health checks fail
→ trigger_deployment   api @ fix-checkout
→ get_deployment_logs  d-81
    STRIPE_KEY=[REDACTED]
    healthcheck 200 OK (3/3)
✓ d-81 is live on api. Health checks pass.
```

Your agent can check status, deploy, roll back, read logs and run backups. Secret values are masked on the server, so they never reach the model.

<details>
<summary>Config for Cursor, Codex, OpenCode and other MCP clients</summary>

Cursor / `mcpServers` JSON:

```json
{
  "mcpServers": {
    "havnr-prod": { "command": "havnr", "args": ["mcp", "prod-eu-01"] }
  }
}
```

Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.havnr-prod]
command = "havnr"
args = ["mcp", "prod-eu-01"]
```

OpenCode (`opencode.json`):

```json
{
  "mcp": {
    "havnr-prod": {
      "type": "local",
      "command": ["havnr", "mcp", "prod-eu-01"]
    }
  }
}
```

</details>

### 🗂️ One server or many

Open another terminal and run `havnr staging`: it picks the next free port (`7800`, `7801`, …), so each server gets its own tab. When you want every server in one place, with teammates and roles, link them to [Havnr Cloud](https://havnr.dev) with `havnr link`.

### 🔒 Nothing stored, nothing exposed

`havnr` keeps no config files, no server list and no keys on your laptop. Your server opens no management port to the internet: the dashboard is reachable only through your own SSH connection. Close the terminal and it's gone. [More on how this works ↓](#why-you-can-trust-it)

## Install

```sh
brew install havnr/tap/havnr
```

Or download a build-provenance attested archive for macOS or Linux (arm64, x86_64) from [Releases](https://github.com/havnr/havnr-cli/releases).

## Commands

| Command | What it does |
| :-- | :-- |
| `havnr` | Pick a host from `~/.ssh/config`, set it up if needed, and open its dashboard |
| `havnr <host>` | The same, for a named host or `user@host` |
| `havnr mcp <host>` | Connect an AI agent to the server over MCP (stdio) |
| `havnr link <host> <token>` | Set the server up if needed and link it to Havnr Cloud (`-` reads the token from stdin) |
| `havnr init <host> [--force]` | Set up the server without opening the dashboard (`--force` recreates the service) |

Flags: `--port <n>` local port (default `7799`), `--no-open` don't launch the browser, `-p <port>` SSH port, `--force` force service recreate during initialization. See `havnr --help`.

## Why you can trust it

- **Stateless.** No local database, no config file, no key directory. Hosts come from `~/.ssh/config`, and authentication is your own OpenSSH agent.
- **No public management port.** On the server, Havnr listens on a Unix socket, not a TCP port. `havnr` reaches it through your SSH connection.
- **Locked to your machine.** The local dashboard binds to `127.0.0.1` only, and refuses requests from other websites and DNS-rebinding pages.
- **Auditable.** Everything `havnr` runs on your server is two short shell scripts in [`bootstrap/`](bootstrap/), compiled into the binary and never downloaded at run time.
- **Verifiable.** Releases are built in public GitHub Actions with signed build provenance.

<details>
<summary>Security details</summary>

**Local proxy guards.** The proxy has no login. It rejects any request whose `Host` is not a loopback name (blocking DNS rebinding), rejects cross-origin `Origin` headers, and requires a same-origin `Origin` on mutating requests and WebSocket upgrades (`/mcp` excepted, since MCP clients send none). To reach the dashboard from another machine, forward the port over SSH: `ssh -L 7799:127.0.0.1:7799 <laptop>`.

**What runs on your server.**

| Script | Runs during |
| :--- | :--- |
| [`prepare-host.sh`](bootstrap/prepare-host.sh) | `init`: install Docker if missing (distro package or get.docker.com), init Swarm, create the `havnr` overlay network |
| [`start-core.sh`](bootstrap/start-core.sh) | `init`: create or update the `havnr-core` Swarm service |

The scripts are embedded with `go:embed` and piped to `sh -s` over SSH. On the server they may install Docker and pull the `ghcr.io/havnr/havnr-core` image. Apart from these, `havnr` forwards `/run/havnr/admin.sock` over SSH and runs only `true` (a reachability check) and `uname -sm` (see [`internal/ssh/bootstrap.go`](internal/ssh/bootstrap.go)).

**Verifying a release.**

```sh
gh attestation verify havnr-aarch64-apple-darwin.tar.xz --repo havnr/havnr-cli
```

</details>

## Building from source

```sh
go build -o havnr ./cmd/havnr
go test -race ./...
```

`havnr` depends only on the Go standard library and `golang.org/x/sys`.

## Contributing

This repository is a published snapshot of `havnr`'s source, synced from upstream on each release. Issues and pull requests are welcome: accepted changes are applied upstream and appear in the next sync, so pull requests are closed rather than merged.

## License

[Apache License 2.0](LICENSE). To report a vulnerability, see [SECURITY.md](SECURITY.md).
