# GoQuark

[中文](README.md) · English

<p align="center">
  <img src="docs/banner.png" alt="GoQuark" width="480">
</p>

<p align="center">
  <strong>Unofficial</strong> CLI / TUI / MCP client for Quark Drive (夸克网盘)
</p>

<p align="center">
  QR login · Fast download · Interactive browser · Agent-ready
</p>

<p align="center">
  <img alt="version" src="https://img.shields.io/badge/version-1.4.0-blue">
  <img alt="go" src="https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go">
  <img alt="license" src="https://img.shields.io/badge/license-AGPL--3.0-blue">
  <img alt="platform" src="https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey">
</p>

---

## What is it?

GoQuark is a **Go** client for Quark cloud drive, aimed at terminals and automation:

| Area | Capability |
|------|------------|
| Login | **QR code** via the Quark app or WeChat |
| Download | Speed **close to the real client**; queue, pause/resume, progress & ETA |
| Browse | Terminal **TUI**: select, multi-select, context menu, download center |
| Scripts | CLI + pipe / `--json` output |
| Agents | **MCP** (stdio) for Claude Desktop, Cursor, etc. |

> **Not official.** Not affiliated with, endorsed by, or partnered with Quark, UC, Alibaba Group, or their affiliates.  
> For learning and research. Use at your own risk. See [Disclaimer](#disclaimer) and [DISCLAIMER.md](docs/DISCLAIMER.md).

---

## Features

- QR login with the Quark app or WeChat; local device profile with customizable name  
- Multi-file and recursive folder downloads, download center, history  
- Pause / resume / cancel; safe shutdown on quit  
- Browse & account info (`ls` / `whoami`)  
- Terminal UI (mouse-friendly)  
- MCP tools: status, device, user, list, download queue, update  
- Version injected at build time (see [Versioning](#versioning))

<p align="center">
  <img src="docs/screenshot-tui.png" alt="GoQuark TUI" width="820">
</p>

> ⭐ If this project helps you, a **Star** would be greatly appreciated!  
> 🤝 Issues and **pull requests** are welcome too — see [Contributing](#contributing).

---

## Architecture

**CLI / TUI / MCP** share one core library.

```mermaid
flowchart LR
  CLI --> Core[Core library]
  TUI --> Core
  MCP --> Core

  Core --> Auth[Auth]
  Core --> Download[Download]
  Core --> Config[Config]
  Core --> Update[Update]
  Core --> Output[Output]
```

| Module | Role |
|--------|------|
| **CLI** | Command-line entry: login, list, download, update, etc. |
| **TUI** | Interactive terminal UI: browse, multi-select, download center |
| **MCP** | stdio tools for agents (same capabilities) |
| **Core library** | Shared logic: auth, download, config, update, output |

---

## Install

**Recommended: one-liner** (downloads the right binary from [GitHub Releases](https://github.com/ButterFuture/GoQuark/releases) — **no Go install needed**):

```bash
curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash
```

Default path: `~/.local/bin/goquark` (or `/usr/local/bin` if writable). Options:

```bash
curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash -s -- --version v1.4.0
curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash -s -- --dir ~/.local/bin
```

**Or with Homebrew** (macOS / Linux):

```bash
brew install ButterFuture/tap/goquark
```

Upgrade with `brew upgrade goquark`; `goquark update` and the TUI's update use it for you.

**Or download a Release asset manually:**

1. Open <https://github.com/ButterFuture/GoQuark/releases>
2. Pick the file for your OS/arch (e.g. `goquark_*_linux_amd64`)
3. Optionally verify with `SHA256SUMS`
4. `chmod +x` and place it on your `PATH` as `goquark`

```bash
chmod +x goquark_1.4.0_linux_amd64
sudo mv goquark_1.4.0_linux_amd64 /usr/local/bin/goquark
```

After install, **start with the TUI**:

```bash
goquark tui
```

Upgrade: re-run the install script, or `goquark update --yes`. For a Homebrew install, `goquark update` and the TUI's update run `brew upgrade goquark` instead.

**macOS launcher (optional):** `GoQuark.app` in `~/Applications` opens the TUI in Terminal from Finder, Launchpad or the Dock.

- The one-line install asks whether to add it (default no); `--app` adds it without asking, `--no-app` skips the question.
- If the install did not ask, the TUI asks once on its first start; later, press `a` on the TUI's `i` info page to add it, or `x` there to remove it.
- From the command line: `goquark app install` adds it, `goquark app status` shows it, `goquark app remove` removes it.

The launcher only starts the installed `goquark` and does not contain it, so updates need no new launcher; it is made on your Mac, so macOS does not block it.

<details>
<summary>Build from source (optional, needs Go)</summary>

See **[docs/BUILD.md](docs/BUILD.md)**.

</details>

---

## Quick start

**Preferred: TUI** (browse, download, and download center in the terminal)

```bash
goquark tui
```

First launch walks you through QR login. For most day-to-day use, stay in the TUI.

<details>
<summary>CLI usage (scripts / automation)</summary>

```bash
goquark login          # QR login (terminal + qrcode.png)
goquark login --wechat # scan with WeChat instead
goquark logout         # log out (the device profile is kept)
goquark device
goquark whoami
goquark ls /
goquark download /cloud/path/file.mkv
goquark downloads
goquark downloads --watch
goquark mcp
goquark version
```

</details>

| Item | Detail |
|------|--------|
| Config | `~/.config/goquark/config.json` |
| Override | `GOQUARK_CONFIG` or `-config` |
| Default download dir | `~/Downloads/GoQuark` (`download_dir` / `GOQUARK_DOWNLOAD_DIR`) |
| Files downloading at once | 3 by default, the rest queue; `max_downloads` in the config sets 1–10, MCP can change it too |
| Part workers per file | `concurrency` in the config file, 1–12, applies to any account; left out, it is 4 for ordinary accounts and 12 for members. Downloads share a cap of 12 CDN requests; MCP can change it too |
| Automatic retries | A failed download is retried 3 times, after 10 s, 30 s and 90 s; while it waits it is back in the queue and holds no download slot. `download_retries` in the config sets 1–10, a negative value turns it off, MCP can change it too. An expired login, a file the drive refuses and local disk errors are not retried |

New downloads use parts from 8 MiB; smaller files use one stream with resume. Existing multipart tasks keep their part maps. See [PC client compatibility](docs/CLIENT_COMPATIBILITY.md) for device identity and the remaining differences.

New device names use the host's model name (macOS) or manufacturer (Windows) and actual username; valid saved names stay unchanged. New local GUIDs use UUID v4, while existing identifiers and sessions are kept. An external security component's business identity can be supplied as `device.wsguid`, and its encrypted login identity as `device.login_ut`. These have separate scopes and are omitted from device displays.

Session cookies stay **local only**. Never commit or share a config that contains cookies.

---

## TUI (summary)

| Key | Action |
|-----|--------|
| Click / Space | Select |
| `d` | Download selected files or folders (recursive) |
| `t` | Download center |
| Right-click / `m` | Menu |
| `p` / `r` / `x` / `c` | Pause / resume / cancel / clear finished (in center) |
| `q` | Quit (confirms; safely pauses active jobs) |
| `Tab` | Login screen: switch between Quark-app and WeChat scan (Quark by default) |
| `o` | Log out (after confirming; pauses downloads, ends the session on the server and locally) |
| `?` | List every shortcut of the current view |

Files and folders can be picked together. The selected folder's own name, every subdirectory and the empty ones are kept, so picking `docs` saves to `<download dir>/docs/sub/file`.
In the download center a downloaded folder takes one row with the progress of the whole folder; Enter or a double-click opens it level by level. Every level lists folders above files, each ordered downloading → failed → queued → paused → finished; a row whose status changes shows it in place and moves about 4 seconds later, and a paused row stays put. Folders downloaded with 1.0.6 that are still in the history are grouped too after the update. How many files download at once is `max_downloads` above; per-file chunk concurrency (`concurrency`) is a separate setting. The CLI and MCP download entry points take files only.

Downloads are run by a background download service: the TUI, MCP and `goquark download` share one queue and one history, so running them at once no longer makes them overwrite each other. The service starts with the first download and exits when nothing is downloading and no GoQuark process is connected. After an update, running downloads carry on and the service switches to the new version once they finish. The download history is a SQLite database, `downloads.db`, in the config directory (an earlier `downloads.json` is imported on first start), and the service logs to `download-service.log` there; `GOQUARK_DOWNLOAD_SERVICE=off` makes each process download on its own.

The first time you quit the TUI with downloads running, it asks whether to pause them or let them finish in the background, with “don't ask again” ticked by default. The choice is kept as `tui_quit_downloads` (`pause` / `background`) in `config.json`; remove it, or set `tui_quit: "ask"` with the MCP tool `goquark_download_settings`, to be asked again.

---

## MCP

stdio server: host runs `goquark mcp` (**absolute path** required).

1. Install `goquark` to a fixed path  
2. Add the JSON below to Claude Desktop / Cursor / other hosts  
3. Agents discover tools automatically (login via QR, browse, download, …)

### Claude Desktop

- macOS: `~/Library/Application Support/Claude/claude_desktop_config.json`  
- Windows: `%APPDATA%\Claude\claude_desktop_config.json`

```json
{
  "mcpServers": {
    "goquark": {
      "command": "/path/to/goquark",
      "args": ["mcp"]
    }
  }
}
```

### Cursor / other stdio hosts

```json
{
  "mcpServers": {
    "goquark": {
      "command": "/path/to/goquark",
      "args": ["mcp"]
    }
  }
}
```

<details>
<summary>More: MCP tools</summary>

| Tool | Description |
|------|-------------|
| `goquark_status` | Login/config/version |
| `goquark_login` | Start QR login (`method`: `quark` app, default, or `wechat`); returns **labeled** `qr_url` / `qr_content` / `qr_ascii` |
| `goquark_login_poll` | Poll until `logged_in` |
| `goquark_logout` | Log out: pauses downloads, ends the session on the server, then clears it locally; the device is kept |
| `goquark_device` | Local device profile |
| `goquark_whoami` | Account info |
| `goquark_ls` | List directory |
| `goquark_stat` | Path / fid metadata |
| `goquark_download` | Download |
| `goquark_downloads` | Task list |
| `goquark_download_control` | Pause / resume / cancel |
| `goquark_download_settings` | Read / change files downloading at once (`max_downloads`) and automatic retries of failed downloads (`retries`); saved to the config by default |
| `goquark_check_update` | Check update |
| `goquark_update` | Apply update (`apply=true`) |

</details>

---

## Versioning

| Item | Detail |
|------|--------|
| Source of truth | Root [`VERSION`](VERSION) (currently **1.4.0**) |
| Build inject | `scripts/build.sh` / CI via `-ldflags` |
| Local `go run` | Shows `dev` if not injected |

```bash
./scripts/version.sh
./scripts/build.sh
goquark version
```

Version numbers follow semver: a release with only fixes raises the last number (1.1.0 → 1.1.1), one that adds or changes features raises the middle one (1.1.x → 1.2.0), and the first is kept for breaking changes. Up to 1.0.6 every release raised the last number; 1.1.0 is where the rule starts.

Release flow: ship features → bump `VERSION` → tag `v1.4.0` → CI / Release.

---

## Tech stack

| Layer | Choice |
|-------|--------|
| Language | Go |
| TUI | Bubble Tea, Lip Gloss |
| Network | Go `net/http`, TLS |
| Agents | MCP (stdio) |
| Config | JSON under `~/.config/goquark/` |

Downloads use concurrent HTTP and a local task manager (queue, pause/resume, progress UI). Goal: **speed close to the real client**.

---

## License

Original code is **[GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE)**.

- **Attribution required** — keep the copyright and license notice  
- **Copyleft (AGPL)** — if you distribute or offer a modified version as a network service, you must provide corresponding source under AGPL-3.0  
- Third-party dependencies keep their own licenses  
- Full third-party list: [`docs/ACKNOWLEDGMENTS.md`](docs/ACKNOWLEDGMENTS.md)  

```text
Copyright (c) 2026 ButterFuture
```

---

## Disclaimer

**Read before use. Using this software means you accept the following.**

1. **Unofficial** — Not a Quark / UC / Alibaba product.  
2. **Learning / research** — Do not violate law or platform terms.  
3. **Your risk** — Account, data, privacy, membership impact, etc.  
4. **Copyright** — You are responsible for content you download or share.  
5. **AS IS** — No warranty; APIs may change; no duty to maintain forever.  
6. **Third-party libs** — Follow their licenses.  

Short form: [DISCLAIMER.md](docs/DISCLAIMER.md).

### Rights / takedown

Email: `ButterFuture@proton.me`  
Subject: `[GoQuark] Takedown / Rights Notice`  
Include: identity & contact, paths/commits, rights basis, requested action.

---

## Security

- Never paste cookies from `config.json` into chat, screenshots, or CI logs  
- Run CLI / MCP only on machines you trust  
- Verify Release checksums when installing binaries  

---


## Contributing

**Issues** and **pull requests** are welcome — bug fixes, new features, docs and
translation improvements alike.

- Run `go build ./...`, `go vet ./...` and `go test -race ./...` before you open one
- Follow `gofmt`; please cover new logic with tests
- If a change writes files, joins paths or parses untrusted input, say in the PR
  which edge cases you considered (path traversal, symlinks, two jobs writing one
  file). Those changes get the closest review
- Never include cookies, tokens or personal account data in a commit

Treat every file name the drive returns as untrusted: sanitise each path
component through `download.SanitizeFilename` before joining, never after.

---

## Documentation

| Doc | Description |
|-----|-------------|
| [`docs/DISCLAIMER.md`](docs/DISCLAIMER.md) | Disclaimer |
| [`docs/CHANGELOG.md`](docs/CHANGELOG.md) | Changelog |
| [`docs/ACKNOWLEDGMENTS.md`](docs/ACKNOWLEDGMENTS.md) | Third-party licenses (compliance) |
| [`docs/README.md`](docs/README.md) | Docs index |
| [`LICENSE`](LICENSE) | Full AGPL-3.0 |

## Status

Stable and actively maintained. QR login, browsing, multi-connection downloads,
recursive folder downloads, the download center, resume, self-update and the MCP
tools are all in place; binaries for each platform are on
[Releases](https://github.com/ButterFuture/GoQuark/releases).

What changed in each version is in [`docs/CHANGELOG.md`](docs/CHANGELOG.md).

Planned: folders through the CLI and MCP download entry points, broader MCP tools.

---

<p align="center">
  Made with Go · AGPL-3.0 · Unofficial
</p>
