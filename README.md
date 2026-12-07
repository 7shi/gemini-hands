<p align="center">
  <img src="docs/icon.svg" width="112" height="112" alt="Gemini Hands icon: a gold hand and spark on navy">
</p>

<h1 align="center">Gemini Hands</h1>

<p align="center">
  <a href="./README.md">English</a> · <a href="./README.zh.md">简体中文</a>
</p>

<p align="center">
  Local MCP hands for <strong>Gemini on the web</strong> and the Gemini app on this machine.<br>
  The server runs on your computer. Gemini reads files, searches code, and runs commands through it.
</p>

<p align="center">
  <img src="docs/gemini-hands-demo-en.gif" alt="Gemini Hands: start the local server, connect MCP in Gemini, and operate local files from the web" width="800" />
</p>

<p align="center"><img src="docs/architecture.svg" alt="Gemini on the web reaches this computer over HTTPS. Gemini Hands listens locally and works with files and commands."></p>

- Listens on a local port. Gemini on the web arrives through **Tailscale Funnel**, a **Cloudflare** tunnel, or your own HTTPS reverse proxy
- Tool names and PascalCase arguments follow Antigravity / original agy (`Path`, `CommandLine`, `Confirm`)
- HTTP serves Streamable MCP (`/mcp`) plus OAuth; a local subprocess can use `stdio` with no config
- One HTTP process per machine. `run_command` uses an OS sandbox when this machine supports it (macOS Seatbelt or Linux bubblewrap). Without that sandbox, destructive commands are refused until you `Confirm`. Sessions claim write paths
- UI language defaults to **English**; switch to Chinese in the setup screen or with `language=zh`

## Contents

- [Requirements](#requirements)
- [Install](#install)
- [Go binary](#go-binary)
- [Five-minute start](#five-minute-start)
- [Connect Gemini on the web](#connect-gemini-on-the-web)
- [Four connection modes](#four-connection-modes)
- [Tailscale and cloudflared](#tailscale-and-cloudflared)
- [Commands](#commands)
- [Configuration](#configuration)
- [Tools](#tools)
- [Behavior](#behavior)
- [Local stdio](#local-stdio)
- [Audit page and icon](#audit-page-and-icon)
- [Process and ports](#process-and-ports)
- [Troubleshooting](#troubleshooting)
- [Environment](#environment)
- [Development](#development)
- [License](#license)

## Requirements

- Windows, macOS (Apple Silicon or Intel), or Linux
- A release binary from [GitHub Releases](https://github.com/luckfu/gemini-hands/releases). Python 3.12+ and [uv](https://docs.astral.sh/uv/) are only for running the Python app from a checkout
- Gemini on the web: an HTTPS hostname (Tailscale Funnel or Cloudflare is enough)
- Tailscale mode: signed-in Tailscale app, Funnel and HTTPS certificates enabled in the admin console
- Cloudflare mode: `cloudflared` on `PATH` (no Cloudflare account)

## Install

[GitHub Releases](https://github.com/luckfu/gemini-hands/releases) publishes two single-file builds on the same release. Download them from [releases/latest](https://github.com/luckfu/gemini-hands/releases/latest). Python and uv are not required for either file. The Go files have been on that release since v0.1.2. The Python release workflow attaches `gemini-hands-*` to the same tag. The names do not overlap.

| Machine | Python (`gemini-hands-*`) | Go (`gemini-hands-go-*`) |
|---|---|---|
| Linux x86_64 | `gemini-hands-linux-x86_64` | `gemini-hands-go-linux-x86_64` |
| Linux aarch64 | `gemini-hands-linux-aarch64` | `gemini-hands-go-linux-aarch64` |
| macOS Apple Silicon | `gemini-hands-macos-arm64` | `gemini-hands-go-macos-arm64` |
| macOS Intel | — | `gemini-hands-go-macos-amd64` |
| Windows x86_64 | — | `gemini-hands-go-windows-x86_64.exe` |

`gemini-hands-*` is the Python build (PyInstaller). `gemini-hands-go-*` is the Go build. macOS Intel and Windows use the Go file. Linux and macOS Apple Silicon can use either file. Both cover the same surface: `stdio` and `serve` (local, Tailscale Funnel, Cloudflare, and public HTTPS), OAuth and the approval page, the audit page, icons, the CLI (`init`, `setup`, `doctor`, `status`, `password`, `url`, `stop`, `config`), and the file, search, and command tools, plus Code Mode.

Python download (Linux and Apple Silicon):

```bash
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) asset=gemini-hands-linux-x86_64 ;;
  Linux-aarch64) asset=gemini-hands-linux-aarch64 ;;
  Darwin-arm64) asset=gemini-hands-macos-arm64 ;;
  *) echo "No Python binary for $(uname -s) $(uname -m). Download the Go file (gemini-hands-go-*) from the table." >&2; exit 1 ;;
esac
curl -fL -o gemini-hands "https://github.com/luckfu/gemini-hands/releases/latest/download/${asset}"
chmod +x gemini-hands
sudo mv gemini-hands /usr/local/bin/gemini-hands
gemini-hands serve
```

The command picks the Python file for this machine. On this aarch64 host it downloads `gemini-hands-linux-aarch64`. Linux Python binaries run on glibc 2.34 or newer (RHEL 9, Ubuntu 22.04, and later). The macOS binary is unsigned; if Gatekeeper blocks it, run `xattr -d com.apple.quarantine "$(command -v gemini-hands)"`.

Go download (Linux, Apple Silicon, and Intel Mac):

```bash
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) asset=gemini-hands-go-linux-x86_64 ;;
  Linux-aarch64) asset=gemini-hands-go-linux-aarch64 ;;
  Darwin-arm64) asset=gemini-hands-go-macos-arm64 ;;
  Darwin-x86_64) asset=gemini-hands-go-macos-amd64 ;;
  *) echo "No Go binary for $(uname -s) $(uname -m)." >&2; exit 1 ;;
esac
curl -fL -o gemini-hands "https://github.com/luckfu/gemini-hands/releases/latest/download/${asset}"
chmod +x gemini-hands
sudo mv gemini-hands /usr/local/bin/gemini-hands
gemini-hands serve
```

Windows x86_64:

```powershell
curl.exe -fL -o gemini-hands.exe "https://github.com/luckfu/gemini-hands/releases/latest/download/gemini-hands-go-windows-x86_64.exe"
.\gemini-hands.exe serve
```

Linux Go binaries are statically linked (`CGO_ENABLED=0`) and do not need the system glibc. macOS Go binaries are unsigned; clear quarantine the same way. On Windows, `run_command` uses `cmd.exe /C`.

The Python app in this repository is the behavioral baseline. Running it from a checkout still uses uv, and its release workflow still publishes `gemini-hands-*`.

```bash
git clone https://github.com/luckfu/gemini-hands.git
cd gemini-hands
uv sync
uv run gemini-hands serve
```

Commands below are written as `uv run gemini-hands`. With either release binary, drop the `uv run` prefix.

## Go binary

`native/` is the released Go build of the same app. The setup screen follows the Python Textual layout: language, how others reach this machine, listen port, workspace, the HTTPS field on remote modes, the MCP URL on the form, and Save and start / Save only / Cancel (or Back). `gemini-hands` with no arguments opens setup when the terminal is interactive. `serve` follows `~/.gemini-hands/config.json`, including Funnel and trycloudflare when those modes are selected.

Code Mode runs in this binary's worker. That keeps the release builds at `CGO_ENABLED=0`. The worker is not CPython. Snippets can use the worker's safe builtins, comprehensions, `for`, `try`, f-strings, `def`, and `await tools.*`. `class`, `with`, `match`, `yield`, walrus assignments, and decorators are rejected. `re` is Go's RE2 engine, so backreferences and look-around are not available.

## Five-minute start

```bash
uv run gemini-hands serve
```

If there is no config yet, the terminal UI opens. Pick how Gemini should reach this machine, set a workspace, **Save and start**.

<p align="center"><img src="docs/setup.svg" alt="Setup screen: language, connection mode, port, workspace, and the MCP URL on the form"></p>

Startup prints the MCP URL and the owner password. You can also ask later:

```bash
uv run gemini-hands url         # https://…/mcp for Gemini on the web
uv run gemini-hands password    # owner password; copied to the clipboard
```

Paste the URL into a custom Gemini connector. Leave Client ID / Secret empty. On the authorize page, paste the owner password.

<p align="center"><img src="docs/home.svg" alt="Home screen after setup: MCP URLs, owner password, Start server and Edit config"></p>

Day to day:

```bash
uv run gemini-hands serve      # start
uv run gemini-hands stop       # stop
uv run gemini-hands setup      # edit config
uv run gemini-hands doctor     # check the tunnel
```

Language (English is the default):

```bash
uv run gemini-hands config set language=zh    # 中文
uv run gemini-hands config set language=en    # English
```

## Connect Gemini on the web

```mermaid
sequenceDiagram
    participant You
    participant Hands as Gemini Hands
    participant Gemini as Gemini on the web
    You->>Hands: serve (Funnel or Cloudflare)
    Hands-->>You: https://host/mcp + owner password
    You->>Gemini: Custom connector URL, empty client id/secret
    Gemini->>Hands: OAuth register + authorize
    You->>Hands: paste owner password
    Hands-->>Gemini: code + tokens
    Gemini->>Hands: MCP tools
```

1. The server must be running.
2. Open [gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors) → **+ Custom**.
3. MCP Server URL is the output of `uv run gemini-hands url`, for example:

   ```text
   https://macbook-air.your-tailnet.ts.net/mcp
   https://xxxx.trycloudflare.com/mcp
   ```

4. Leave **Client ID** and **Client Secret** empty. Dynamic client registration accepts Gemini’s six `oauth-redirect*.googleusercontent.com` callbacks.
5. On the approve page, paste the owner password from the start log or `uv run gemini-hands password`. It lives in `~/.gemini-hands/auth.json` as `ownerToken`. It is not your Google password.
6. After it connects, ordinary chat and Gemini Task can call tools.

Google binds a connector by **hostname**. Do not hang a second test connector on the same host or you will get 401s. Use another hostname for parallel tests (for example `*.ts.net` vs `*.trycloudflare.com`).

A trycloudflare hostname changes every start; update the connector. A Tailscale Funnel hostname usually follows the machine name and can stay.

## Four connection modes

<p align="center"><img src="docs/modes.svg" alt="local, tailscale, cloudflare, and public connection modes"></p>

Gemini Hands always listens on this machine (`public` listens on `0.0.0.0`). Remote modes forward HTTPS to that port. Default port `7676`.

| Mode | `connect` | Gemini on the web | Who opens the tunnel |
|---|---|---|---|
| This machine only | `local` | cannot connect | none. Use `http://127.0.0.1:7676/mcp` or stdio |
| Tailscale Funnel | `tailscale` | `https://machine.ts.net/mcp` | `serve` runs `tailscale funnel --bg --yes <port>` |
| Cloudflare tunnel | `cloudflare` | `https://xxxx.trycloudflare.com/mcp` | `serve` runs `cloudflared` for trycloudflare |
| Existing public HTTPS | `public` | your `https://domain/mcp` | your reverse proxy forwards 443 |

### local

For clients on this computer. No OAuth. Use it for the Gemini app, debugging, or `stdio`.

### tailscale

1. Install and sign in to Tailscale ([downloads](https://tailscale.com/download)).
2. In [admin DNS](https://login.tailscale.com/admin/dns) turn on **HTTPS certificates** and **Funnel**.
3. `gemini-hands config set connect=tailscale` then `serve`. Leave the URL empty; Funnel is enabled on start. If `tailscale` is missing, `serve` prints install notes and exits.
4. The hostname is usually `https://<machine>.<tailnet>.ts.net` and stays stable.

### cloudflare

In the Go native binary, `cloudflared` is resolved from `GEMINI_HANDS_CLOUDFLARED`, an optional bundled binary (`cd native && make build-bundled`), `~/.gemini-hands/bin/cloudflared`, `PATH`, or auto-downloaded (with SHA256 verification) on `serve`:

- **Quick Tunnel (`*.trycloudflare.com`, zero account)**:

  ```bash
  gemini-hands init --connect cloudflare
  gemini-hands serve
  ```

  `serve` prints the assigned public domain and `/mcp` URL on startup. Gemini on the web must use the hostname printed **this** start.

- **Named Tunnel with your own domain & token (fixed URL)**:

  1. Create a tunnel in Cloudflare Zero Trust (**Networks → Tunnels**) and configure a **Public Hostname** pointing to `http://127.0.0.1:7676`.
  2. Save the tunnel token (stored in `~/.gemini-hands/cloudflare.json` with `0600` permissions) and start:

     ```bash
     gemini-hands init --connect cloudflare --cf-token <CF_TUNNEL_TOKEN>
     # Or update anytime via:
     gemini-hands config set cf-token=<CF_TUNNEL_TOKEN> cf-protocol=http2 bearer-token=auto
     gemini-hands serve
     ```

- **Restricted networks & standard MCP clients**: `init`, `config set`, and `serve` also support `--protocol auto|http2|quic` (`GEMINI_HANDS_TUNNEL_PROTOCOL`), `--proxy <url>` (`GEMINI_HANDS_TUNNEL_PROXY` / `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY`), and `--bearer-token <token|auto>` (constant-time Bearer auth accepted alongside OAuth 2.1). Clear a saved token anytime with `gemini-hands config set cf-token=` to return to `trycloudflare`.
- **External daemon**: If you run `cloudflared` separately outside Gemini Hands, leave `--cf-token` unset and set `publicBaseUrl` to `https://space.your.domain` so `serve` does not start another `cloudflared`.

A Named Tunnel that forwards HTTPS to `http://127.0.0.1:7676` still sends the public hostname in `Host`. The Go server listens on loopback, and the MCP SDK answers a non-loopback Host on that connection with HTTP 403. Putting the public origin in config (this step) allowlists that hostname and port 443 only; every other non-loopback Host is still rejected. The Python server already allowlists the same hostname.

To leave the SDK check untouched, in Cloudflare Zero Trust edit the published application route, open Additional application settings → HTTP Settings, and set **HTTP Host Header** to `127.0.0.1:7676` (the origin port). Keep the public hostname and the origin service as they are.

### public

Nginx / Caddy / a cloud load balancer already terminates TLS. Gemini Hands listens on `0.0.0.0:<port>`. Config holds the HTTPS origin that already opens in a browser, without `/mcp`.

## Tailscale and cloudflared

Only Gemini on the web needs a tunnel. `stdio` / `connect=local` do not.

### Tailscale

| OS | Typical install |
|---|---|
| macOS | App from the site, or `brew install --cask tailscale` |
| Windows | Installer, or `winget install Tailscale.Tailscale` |
| Linux | Distro package from the site, or `curl -fsSL https://tailscale.com/install.sh \| sh` |

### cloudflared

| OS | Typical install |
|---|---|
| macOS | `brew install cloudflared` |
| Windows | `winget install Cloudflare.cloudflared`, or the `.msi` |
| Debian / Ubuntu | Cloudflare apt repo, or a `.deb` from GitHub Releases |
| Other Linux | Matching binary from GitHub Releases, on `PATH` |

Do not assume every machine has `brew`. `cloudflared --version` and `tailscale status` should work in a terminal.

## Commands

```text
gemini-hands                 Open the UI. Create config if missing; start or edit if it exists
gemini-hands setup           Jump straight to the edit form
gemini-hands config          Show current config (same as config show)
gemini-hands config show
gemini-hands config path     Print ~/.gemini-hands/config.json
gemini-hands config set …    Change fields without rewriting everything
gemini-hands password        Print the owner password and copy it
gemini-hands url             Print the MCP URL for Gemini on the web
gemini-hands serve           Start HTTP. Opens the UI if config is missing
gemini-hands serve --setup   Edit config, then start
gemini-hands serve --stdio   Same as stdio
gemini-hands stop            Stop the running HTTP server
gemini-hands doctor          Check mode, URL, and tunnel
gemini-hands status          Same as doctor
gemini-hands stdio           Local subprocess; no config required
gemini-hands help            Long help, or `help stdio` / `help serve` / `help init`
gemini-hands version         Print the version
gemini-hands init            Write a full config from flags (needs --connect)
```

When `config.json` already exists, `gemini-hands serve` starts the server and skips the setup UI. A bare `gemini-hands` or `gemini-hands serve --setup` opens it.

`stdio` and `serve` also take `--workspace`, `--hold-ms`, `--audit-log` (or `--no-audit-log`), and `--no-sandbox`. `serve` also takes `--port` and `--listen-host`. `gemini-hands stdio --help` and `gemini-hands serve --help` print those flags. `--no-sandbox` and `GEMINI_HANDS_NO_SANDBOX=1` turn the OS sandbox off and put the Confirm / Refuse guard back in charge.

```bash
gemini-hands setup
gemini-hands config set workspace ~/Documents/gemini-hands
gemini-hands config set connect=cloudflare
gemini-hands config set connect=tailscale
gemini-hands config set port=7676
gemini-hands config set public-url=https://space.example.com
gemini-hands config set workspace=~/project connect=local
gemini-hands config set language=zh
```

Keys for `config set`: `connect`, `port`, `workspace`, `public-url`, `listen-host`, `hold-ms`, `language`. Switching `connect` clears the old public URL so Tailscale / Cloudflare can request a new one.

A running server does not pick up new config by itself:

```bash
gemini-hands stop
gemini-hands serve
```

One-shot write (replaces the whole file, does not merge):

```bash
gemini-hands init --connect cloudflare --port 7676 --workspace ~
gemini-hands init --connect public --public-url https://space.example.com --port 7676
```

## Configuration

Files live in `~/.gemini-hands/` (`GEMINI_HANDS_HOME` overrides). If only `~/.gemini-space` exists, the first start renames it.

| File | Contents |
|---|---|
| `config.json` | Mode, port, workspace, public URL, language |
| `auth.json` | Owner password `ownerToken` |
| `oauth.json` | Persisted OAuth clients and tokens (survives restarts, mode `0600`) |
| `http.json` | Running HTTP process (written on start, removed on exit) |
| `cloudflared.log` | trycloudflare log |
| `tailscale.log` | Funnel log |
| `audit.jsonl` | JSONL tool audit, mode `0600`. At 5 MiB it rotates to `audit.jsonl.1`. On by default |

| Field | Meaning | Default |
|---|---|---|
| `connect` | `local` / `tailscale` / `cloudflare` / `public` | required |
| `listenPort` | Local port | `7676` |
| `listenHost` | Usually omit. `public` defaults to `0.0.0.0`, others `127.0.0.1` | `null` |
| `publicBaseUrl` | HTTPS origin, no `/mcp`. Tailscale / Cloudflare may be empty | `null` |
| `workspace` | Starting directory for `run_command` | home |
| `holdMs` | How long to wait before returning a task id | `45000` (500–55000) |
| `language` | `zh` or `en` for UI and terminal copy | `en` |

The setup screen (`gemini-hands` / `setup`) can change mode, port, workspace, a fixed HTTPS origin, and **中文 / English**. The home screen shows the owner password. `serve` prints it every start.

## Tools

Arguments are PascalCase. Paths must be absolute. There is no separate “open workspace” step.

On initialize, the server adds a short index to `instructions`: the workspace root, `AGENTS.md` and `CLAUDE.md` when they exist, and each skill in `.agents/skills/*/SKILL.md` as `name — description — path`. File bodies are left for `read_file`. If the skill list exceeds the instruction budget, call `list_skills` for the full JSON index.

| Tool | What it does |
|---|---|
| `read_file` | Read text (with 1-based line numbers, max 800 lines / 46080 bytes) or inline PNG/JPEG/GIF/WebP images up to 5 MB. A truncated reply names the next `ByteOffset` and, when the line window was also cut, the next `StartLine` |
| `write_file` | Create or overwrite a regular file inside `workspace`. Existing files need `Overwrite` or `Append` |
| `edit_file` | Replace exact `Target` with `Replacement` (requires unique match unless `ReplaceAll: true`) |
| `list_dir` | List a directory |
| `grep_search` | Search file contents; regex and case-insensitive flags |
| `find_by_name` | Glob filenames, e.g. `*.py` |
| `run_command` | Run zsh (falls back to `/bin/sh`) in the workspace, inside the OS sandbox when it is active. The Windows Go binary uses `cmd.exe /C` and has no sandbox. Non-daemons wait; timeout returns a task id |
| `manage_task` | `list` / `status` / `send_input` / `kill` background commands |
| `execute` | Code Mode snippet calling `await tools.read_file({"Path": "…"})`. The Go worker is not CPython |
| `poll_execution` | Wait on a running `execute` |
| `cancel_execution` | Cancel `execute` |
| `list_skills` | Return the workspace skill index as JSON: each `.agents/skills/*/SKILL.md` name, one-line description, and absolute path, plus `AGENTS.md` / `CLAUDE.md` when present. File bodies are not included. The JSON stays within 56 KB; skills that do not fit move into `omitted` |
| `server_info` | Current mode and MCP URLs, plus `sandbox` (`seatbelt`, `bwrap`, or `none`). Does not read files |

Common `run_command` fields: `CommandLine`, `toolSummary`, `WaitMsBeforeAsync`, `IsDaemon`, `Confirm`.

No web search, browser, cron, or sub-agent swarm. Those are out of scope.

## Behavior

**Workspace.** `workspace` (home by default) is both the starting directory for `run_command` and the directory allowlist for all file and search tools. Paths outside `workspace` (including symlinks pointing outside) and sensitive credential directories (`~/.gemini-hands`, `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.kube`, `~/.docker`, `~/.gemini`, `~/.config/gh`, `~/.config/gcloud`) are denied for file tools. When `sandbox` is `none` (Seatbelt or bubblewrap unavailable, nested sandbox, or `--no-sandbox` / `GEMINI_HANDS_NO_SANDBOX=1`), `run_command` also refuses those paths when a command names them. With the sandbox on, `run_command` runs with a writable virtual `$HOME` and can read `~/.ssh/config` and `known_hosts` only; SSH private keys and other credential/personal paths stay blocked. See Command sandbox.

**Initialize index.** MCP `initialize` sends `instructions` that start with the tool guide, then `Workspace root:`, then `AGENTS.md` and `CLAUDE.md` when those files sit at the workspace root. Each convention line includes the absolute path and says to read the file before acting. Skills are indexed only from `<workspace>/.agents/skills/*/SKILL.md`. `.claude/skills`, `.opencode/skills`, and a top-level `skills/` directory are ignored. Each skill is one line, `name — description — path`, from YAML frontmatter. That frontmatter is untrusted: `name` and `description` are sanitized and length-limited, and file bodies are not copied into the instructions. Read a file later with `read_file`. The index is built when the server starts and kept until a convention file or `SKILL.md` mtime changes, so ordinary tool calls do not walk the skills directory again. The instruction text stays within 8 KB. The workspace root and convention files come first. If every skill does not fit, the text keeps the earliest names and ends with `… and M more skills, call list_skills`. `list_skills` returns the JSON index, at most 200 skills, and keeps that JSON within 56 KB by counting any overflow in `omitted`.

**Waiting.** Non-daemon commands wait on the server up to `holdMs` (45s default). After that you get a task id; poll with `manage_task` + `Action=status` + `TaskId`.

**Session isolation.** A Gemini session that wrote a path claims it. Another session cannot write that path or a child of it. Over OAuth, sessions of the same client share their claims: Gemini opens a new MCP session for each batch of tool calls and leaves the old ones open, so per-session claims would block its own later edits. Two conversations with the same Gemini account therefore do not block each other. The Python server does this; the Go server does not yet.

**Command sandbox.** On macOS, `run_command` is wrapped in Seatbelt (`sandbox-exec`) after a short probe confirms it can apply policies (so running inside an already-sandboxed desktop app automatically falls back to `sandbox: none` instead of failing with `sandbox_apply: Operation not permitted`). On Linux, it is wrapped in bubblewrap when `bwrap` is on `PATH` and a short probe succeeds. `server_info` then reports `sandbox` as `seatbelt`, `bwrap`, or `none`. The sandbox is not a closed container:

- **Workspace & virtual `$HOME`.** The workspace and an isolated per-server virtual `$HOME` (with `XDG_*`, `GOCACHE`, npm/uv cache dirs redirected inside, plus harmless git/ssh-client configs copied at startup and cleaned on exit) are writable. Existing host toolchain dirs (`~/go`, `~/.cargo`, `~/.rustup`) remain readable. On Linux, `/tmp` is also a fresh isolated tmpfs (`TMPDIR=/tmp`).
- **Linux (`bwrap`).** Bind-mounts `/` read-only (`--ro-bind / /`) with open network (`--unshare-net` is omitted), binds the writable virtual `$HOME`, and masks sensitive credential directories (including `~/.ssh`), personal folders (`~/Documents`, `~/Desktop`, `~/Downloads`, unless the workspace sits inside them), shell histories, and the audit log. Safe SSH client metadata (`~/.ssh/config`, `known_hosts`, `known_hosts2`) and user `--sandbox-ro` paths stay bind-mounted read-only so `ssh` host aliases and SSH agent forwarding work while SSH private keys remain unreadable.
- **macOS (`seatbelt`).** Denies writes outside the workspace, virtual `$HOME` (except its `.ssh`), and temporary dirs, and denies read/write of credential roots (including `~/.ssh`), personal folders (`~/Documents`, `~/Desktop`, `~/Downloads`, unless inside workspace), shell histories, and audit logs. Safe `~/.ssh/config` / `known_hosts` literals and `--sandbox-ro` subpaths stay readable (read-only), keeping SSH private keys blocked.
- **Fallback.** Windows and hosts where Seatbelt (including nested macOS sandboxes) or bubblewrap cannot run report `sandbox: none` and enforce the static `Confirm` guard. Pass `--sandbox-ro <path>` (repeatable) or set `GEMINI_HANDS_SANDBOX_RO` when a tool needs extra read-only host config access.

While the sandbox is active, local and stdio mode do not ask for `Confirm` before a destructive command. The command is attempted; only the OS restrictions above apply. Remote HTTP mode still waits for **Approve once** on `/web`, then `Confirm: true`, even when the sandbox is on. `--no-sandbox` or `GEMINI_HANDS_NO_SANDBOX=1` forces `sandbox: none`.

If the server process itself only has the system `PATH` (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`), which is common for a GUI launcher, commands also inherit directories from the user's login shell. `GEMINI_HANDS_NO_LOGIN_PATH=1` skips that probe.

**Destructive commands.** This guard runs when `sandbox` is `none`. `rm -rf` aimed at `/`, `/*`, `~`, `*`, recursive `chmod`/`chown`/`find -delete` on root or home, `mkfs` / `shutdown` / `reboot` / `dd`, and destructive `git` (`reset --hard`, `clean -f`, `push --force`) are refused. In remote mode, the owner must click **Approve once** on `/web` before retrying with `Confirm: true`; in local / stdio mode, retry with `Confirm: true` after chat confirmation. `Confirm` is not a way to leave the sandbox.

**Audit log.** Tool calls are appended to `~/.gemini-hands/audit.jsonl` (override with `--audit-log` or `GEMINI_HANDS_AUDIT_LOG`; `off` / `none` or `--no-audit-log` disables it). Each line is JSON with `ts`, `session`, `tool`, `args`, `output`, and `isError`. The file is mode `0600`. At 5 MiB it is renamed to `audit.jsonl.1` and a new file starts. Arguments are clipped to 500 characters and output to 1500. The in-memory audit page still keeps the latest 200 calls.

**Output caps.** A single tool reply is cut at 64 KB, with a note to narrow the query. `list_skills` JSON is cut earlier, at 56 KB. Code Mode keeps logs within 8 KB, a completed `result` within 24 KB, and an `error` within 4 KB. A cut result sets `truncated` and `truncation_note`; cut logs set `logs_truncated`.

**Code Mode.** Use `execute` to touch many files from one isolated worker calling `tools.*`. Each `await tools.*` returns `{"text": str, "isError": bool}`. At most 64 tool calls, 6 concurrent, 120s timeout; `import`, private attributes, and `Confirm: true` are blocked. The Python binary runs that worker as async Python, so `round` and `sleep` accept integers the same way CPython does. The Go worker is not CPython. It accepts the worker's safe builtins, comprehensions, `for`, `try`, f-strings, `def`, and `await tools.*`. `class`, `with`, `match`, `yield`, walrus assignments, and decorators are rejected. `re` is RE2, so backreferences and look-around are not available. A background task that finishes between calls is returned as its own text block, separate from the tool's JSON or file text, so the payload stays valid.

**OAuth.** `local` and `stdio` do not require OAuth. Remote modes enable dynamic client registration for Gemini’s Google redirect hosts and persist clients/tokens in `oauth.json` (`0600`). The Go server reads and writes that same file, including one written by Python. The owner password is only for the approve page.

## Local stdio

For the Gemini app or an editor as a subprocess. No port, no config required:

```bash
uv run gemini-hands stdio
```

Protocol on stdout, human logs on stderr. If a config exists, `workspace` and `holdMs` are reused. Stderr also prints the workspace, the sandbox mode, the audit log path, and a ready-to-copy `mcpServers` JSON block. HTTP startup prints the same block with the MCP URL. `gemini-hands help` prints the long command list; `help stdio` and `help serve` print flags.

## Audit page and icon

After a remote start:

- Audit: `https://hostname/web/` (owner password first)
- Icon: `https://hostname/icon.png` (also `/icon.svg`, `/favicon.png`)

MCP `initialize` sends `title` and `icons`. Gemini’s custom-app UI may still show a default glyph; the files are served.

## Process and ports

Only one HTTP listener. A second `serve` prints the live pid and URLs and exits.

If the preferred port is taken by something else, the next 30 ports are tried and the config is updated (`7676 is in use; using 7677 instead`). If the occupant is this same Gemini Hands process, it will not start a second copy.

`stop` sends SIGTERM. A Cloudflare quick tunnel dies with the process. Tailscale Funnel is node config and may still point at the old port until the next `serve`.

## Troubleshooting

| Symptom | What to do |
|---|---|
| Gemini asks for Client ID / Secret | Dynamic registration failed. Check `POST /register` in the server log, that the process is up, and that the tunnel hostname is allowed |
| Authorize page: what to paste? | `gemini-hands password`, or the `Owner password:` line from `serve` |
| 401 after approve | A second connector on the same hostname, or a trycloudflare host that already rotated |
| POST /token is 400 after the password | The token request used HTTP Basic and left `client_id` out of the form. Both servers accept that. Go also accepts the id and secret in the form for either method. On Python, form-body works for a public client and `client_secret_post`; `client_secret_basic` still requires the Basic header |
| POST /mcp is 403 through a named tunnel | The origin is loopback and `Host` is the public name. Set that origin in config, or set the tunnel HTTP Host Header to `127.0.0.1:<port>` |
| Connected, but no tools | In Gemini Web, select this connected app in the chat |
| `url` is only `http://127.0.0.1` | Remote mode has not started, or the tunnel is still coming up |
| Tailscale Funnel failed | Installed and signed in? Funnel / HTTPS certs on? On `PATH`? See `~/.gemini-hands/tailscale.log` |
| tailscale / cloudflared not found | That mode needs the binary. Install it, then `serve` again. Nothing is auto-installed |
| trycloudflare timed out | `~/.gemini-hands/cloudflared.log`; the network must reach Cloudflare |
| Config changed but behavior did not | `gemini-hands stop && gemini-hands serve` |
| Port in use | Use the port printed at start, or `stop` then start |
| Destructive command refused | Sandbox is off (`server_info` says `none`). Confirm in the chat, then retry with `Confirm: true`. With Seatbelt or bubblewrap active, local mode does not ask; a write outside the workspace fails in the command itself |
| `sandbox` is `none` on Linux | `bwrap` is missing or the probe failed (often a user-namespace restriction). Install bubblewrap, or keep the Confirm guard. `--no-sandbox` forces this on purpose |

```bash
uv run gemini-hands doctor
curl -sS http://127.0.0.1:7676/healthz
curl -sS "$(uv run gemini-hands url | sed 's|/mcp$||')/healthz"
```

## Environment

| Variable | Meaning |
|---|---|
| `GEMINI_HANDS_HOME` | Config directory, default `~/.gemini-hands` |
| `GEMINI_SPACE_HOME` | Same (old name) |
| `GEMINI_HANDS_LANG` | `zh` or `en`, overrides `language` in config |
| `GEMINI_HANDS_NO_SANDBOX` | `1` disables Seatbelt / bubblewrap and uses the Confirm guard |
| `GEMINI_HANDS_SANDBOX_RO` | Extra read-only host paths for sandbox (`os.pathsep`-separated, same as `--sandbox-ro`) |
| `GEMINI_HANDS_AUDIT_LOG` | Audit JSONL path, or `off` / `none` to disable. Default `~/.gemini-hands/audit.jsonl` |
| `GEMINI_HANDS_NO_LOGIN_PATH` | `1` skips probing the Unix login shell `PATH` for GUI launches |

## Development

```bash
uv sync
uv run python -m unittest discover -s tests
cd native && go test ./...
```

Package `gemini_hands`, entry `gemini-hands`. HTTP uses the MCP Python SDK Streamable HTTP transport. The setup UI is Textual. The Python package and the Go module implement the same tool behavior. The Python release workflow still publishes `gemini-hands-*`. The Go module is `native/`, entry `native/cmd/gemini-hands`, and is published on the same GitHub Release.

## License

[MIT](LICENSE)
