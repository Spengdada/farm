<p align="center">
  <img src="docs/assets/farm-icon.png" width="96" alt="Farm icon">
</p>

<h1 align="center">Farm — Self-Hosted Multi-Machine Control Plane &amp; AI MCP Gateway</h1>

<p align="center">
  <strong>One public IP for the Hub. One AI via MCP to safely control all your Windows &amp; Linux machines.</strong><br>
  Native support for <b>Gemini</b> · <b>ChatGPT</b> · <b>Claude</b> · <b>Cursor</b> · <b>Claude Code</b> — Single ~18 MB Go binary with 3-tier MCP onboarding.
</p>

<p align="center">
  <a href="README.md">简体中文</a> · <b>English</b>
</p>

<p align="center">
  <img alt="Version" src="https://img.shields.io/badge/version-1.0.4-2F7BF6?style=flat-square">
  <img alt="MCP" src="https://img.shields.io/badge/MCP-3--Tier%20%7C%20OAuth%202.1-8B5CF6?style=flat-square">
  <img alt="AI Platforms" src="https://img.shields.io/badge/Gemini%20%7C%20ChatGPT%20%7C%20Claude-0EA5E9?style=flat-square">
  <img alt="Platforms" src="https://img.shields.io/badge/Windows%20%7C%20Linux-111827?style=flat-square">
  <img alt="Single binary" src="https://img.shields.io/badge/single%20binary-~18%20MB-16A34A?style=flat-square">
  <img alt="License" src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-6B7280?style=flat-square">
</p>

<p align="center">
  <a href="#preview">Preview</a> ·
  <a href="#highlights">Highlights</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#3-tier-mcp-onboarding">MCP Onboarding</a> ·
  <a href="#architecture--security">Architecture</a> ·
  <a href="CHANGELOG.md">Changelog</a>
</p>

---

**Farm** is a lightweight, self-hosted fleet control plane and **AI MCP Gateway** packaged into a single ~18 MB pure-Go binary (zero external runtime or database dependencies). Deploy the Hub on a single VPS with a static public IP, and onboard your home PCs, office workstations, Linux servers, and 4G edge boxes via **outbound-only WebSocket over TLS** — **no public IP, no inbound ports, and no SSH port forwarding required on managed devices**.

Starting with **v1.0.4**, Farm ships full-stack **MCP (Model Context Protocol)** support directly inside the same binary: connect local AI clients (Claude Desktop, Cursor, Claude Code) in 30 seconds, internal private agents over Bearer Token, or cloud AI platforms (**Google Gemini, ChatGPT, Claude.ai**) via built-in **OAuth 2.1 (PKCE S256 + DCR)** and automatic Let's Encrypt HTTPS.

> **Platforms:** Windows & Linux (x86_64 / ARM64; macOS not yet supported). Prebuilt single binaries are available on [Releases](https://github.com/Spengdada/farm/releases/latest) — **no Go installation required at runtime**.

## Preview

<p align="center">
  <img src="docs/assets/ui-mcp-dark.png" alt="Farm 1.0.4 MCP Gateway Console" width="100%">
  <br>
  <sub>Dedicated MCP Console in <code>farm ui</code>: 3-tier onboarding, least-privilege workspace grants, hot-sync, call audit logs, and Gemini Compatibility Mode</sub>
</p>

<details>
  <summary>View Fleet Overview Console (Windows / Linux / 4G Edge Nodes)</summary>
  <p align="center">
    <img src="docs/assets/ui-overview-dark.png" alt="Farm Fleet Overview Console" width="100%">
  </p>
</details>

## Highlights

- **Outbound-Only Fleet Connectivity**: Agents dial out to the Hub over WSS with SHA-256 certificate pinning and per-node AES-256-GCM encrypted tokens. Works seamlessly behind home NAT, corporate firewalls, and metered 4G links.
- **3-Tier Zero-Friction MCP Onboarding (Same Binary)**:
  - **L1 Local (`farm mcp --stdio`)**: Zero domain, zero open ports — instant Stdio bridge for Claude Desktop / Cursor / Claude Code (16 fleet tools).
  - **L2 Domainless (`farm mcp --listen :8787 --auth token`)**: Streamable HTTP + auto-generated 32-byte Bearer Token for LAN, Tailscale, or WireGuard.
  - **L3 Cloud OAuth 2.1 (`mcp.enabled: true`)**: Built-in HTTPS (`auto_tls` or behind Nginx / Cloudflare Tunnel) + OAuth 2.1 PKCE/DCR for **Gemini**, **ChatGPT**, and **Claude.ai**.
- **Strict AI Safety Boundaries**: Cloud MCP does **not** expose an arbitrary root shell by default. Access is scoped by `client × node × workspace × scope` (read, search, git, write, preset checks, short-lived transfer links), automatically blocks `.env` / private keys, and logs every call to SQLite audit storage.
- **Gemini Compatibility Mode**: Optional, double-confirmed toggle in `farm ui` to reduce repetitive confirmation popups in Gemini during active coding sessions — while keeping all server-side OAuth scopes, workspace allowlists, secret redaction, and audit logs enforced.
- **Dual-Path File Transfer & Pool Scheduling**: Files >= 2 MB attempt ephemeral HTTPS P2P direct transfer (with ephemeral cert pinning + streaming SHA-256 verification) and automatically fall back to Hub chunked relay after 25s, plus `--limit` bandwidth caps for metered 4G nodes.
- **Built-in Web Console (`farm ui`)**: Loopback-only, dependency-free Web UI featuring fleet overview, job history, audit logs, rolling updates (`farm update`), and a dedicated MCP management view.

## Why Farm

| Dimension | Ad-hoc SSH / Tunnel Scripts | Farm 1.0.4 |
| --- | --- | --- |
| **AI / MCP Access** | Custom glue scripts or local-only Stdio | **L1 / L2 / L3 unified in one binary**, supporting local clients & **Gemini / ChatGPT** Cloud OAuth 2.1 |
| **Multi-Machine Networking** | Static IPs, port forwarding, or per-host tunnels | Outbound-only WSS Agent, one-command service install, NAT & 4G friendly with offline spooling |
| **Security Boundary** | Giving AI raw shell access | Scoped `node × workspace × scope` grants, `.env` & private key filtering, full SQLite audit trail |
| **Batch Scheduling** | Manual per-host execution | Pool-based dispatch weighted by free slots & machine strength, P2P file transfer with fallback |
| **Footprint** | Multiple runtimes, DBs & reverse proxies | ~18 MB single pure-Go binary (Hub + Agent + CLI + Web UI + MCP), zero runtime dependencies |

## Quick Start

### 1. Deploy Hub (on one VPS with a static public IP)

Open `8710/tcp` (and `80/443` if enabling L3 `auto_tls`).

**Linux:**

```bash
curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash
```

**Windows (Administrator PowerShell):**

```powershell
irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
```

The installer verifies your environment, downloads and checks `SHA256SUMS`, validates the static public IP (override with `FARM_ALLOW_DYNAMIC_IP=1` if needed), registers the system service, and prints the one-time **admin token**.

### 2. Login on your control machine & open Web UI

Download `farm` / `farm.exe` from [Releases](https://github.com/Spengdada/farm/releases/latest):

```bash
farm login https://<HUB_IP>:8710 --token <ADMIN_TOKEN>
farm ui
```

### 3. Onboard a Windows or Linux device

```bash
farm node add win-home --os windows --alias "Home PC" --show-token
```

Run the printed `farm agent --hub ... --service install` command on the target machine. It connects outbound and appears as `ONLINE` in `farm ls`.

## 3-Tier MCP Onboarding

| Tier | Target AI Clients | Command (same `farm` binary) | Transport & Auth |
| --- | --- | --- | --- |
| **L1 Local** | Claude Desktop / Cursor / Claude Code / Windsurf | `farm mcp --stdio` | **Stdio** · 0 ports / 0 domain / 0 certs |
| **L2 Domainless** | LAN / WireGuard / Tailscale / IP-only agents | `farm mcp --listen :8787 --auth token` | **Streamable HTTP + Bearer Token** |
| **L3 Cloud** | **Gemini** / **ChatGPT** / **Claude.ai** | Hub `mcp.enabled: true` (`auto_tls` or proxy) | **HTTPS + OAuth 2.1 (PKCE/DCR)** |

Generate client config directly:

```bash
# L1 Local (Claude Desktop / Cursor / Claude Code)
farm mcp config --mode local

# L2 Domainless (LAN / Tailscale)
farm mcp --listen :8787 --auth token

# L3 Cloud (verify /healthz and OAuth 2.1 metadata)
farm mcp config --mode domain --domain <your-domain> --check
```

## Architecture & Security

```text
  Local AI (L1 Stdio)     LAN AI (L2 Token)     Cloud AI: Gemini / ChatGPT (L3 HTTPS + OAuth 2.1)
          │                       │                                   │
          └──────────────┬────────┴───────────────────────────────────┘
                         ▼
         CLI / Web UI / MCP Gateway (HTTPS · OAuth 2.1 / Bearer Token / Cert Pinning)
                         │
                   ┌─────▼─────┐
                   │  farm hub │  SQLite WAL · Scheduler · MCP Auth & Audit · Transfer Gateway
                   └──┬─────┬──┘
         outbound WSS │     │ outbound WSS (no public IP / no inbound ports)
              ┌───────┘     └───────┐
         ┌────▼────┐           ┌────▼────┐
         │  agent  │    ...    │  agent  │
         │ Windows │           │  Linux  │
         └─────────┘           └─────────┘
```

- **Pure Go, zero CGO**: Embedded `modernc.org/sqlite` (WAL mode) and embedded HTML/CSS/JS UI assets.
- **5-state job machine**: `queued → running → done / failed / unknown` (`unknown` is never auto-retried on disconnect; `request_id` enforces idempotency; offline spooling preserves outputs).
- **Defense in depth**: SHA-256 certificate pinning, AES-256-GCM encrypted node tokens, Argon2id operator password, IP rate-limiting, constant-time token comparison, and automatic secret redaction across logs and UI.

Detailed documentation (currently in Chinese): [Quickstart](docs/guide/quickstart.md) · [MCP Full Guide](docs/guide/mcp.md) · [Deploy Hub](docs/guide/deploy-hub.md) · [Onboard Device](docs/guide/onboard-device.md) · [Architecture](docs/design/architecture.md) · [Security](docs/design/security.md)

## Build from Source

Requires Go 1.27+ (pure Go, no CGO, no frontend build step):

```bash
make build          # Build native binary
make test           # Run full unit tests (go test ./...)
make release        # Cross-compile linux/amd64, linux/arm64, windows/amd64 + SHA256SUMS
```

## License

**PolyForm Noncommercial 1.0.0** — Free for personal, research, educational, and non-commercial use. Commercial licensing is available separately (see [COMMERCIAL.md](COMMERCIAL.md)).
