# ACP Router

> One [Agent Client Protocol (ACP)](https://agentclientprotocol.com/) router to unify **Claude Code**, **Codex**, **Cursor**, **Antigravity**, and **WorkBuddy Code** inside Zed and other ACP clients.

[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](go.mod)
[![Protocol](https://img.shields.io/badge/ACP-v1-5B46F6)](https://agentclientprotocol.com/)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

**English** | [简体中文](README.zh-CN.md)

---

## Why ACP Router?

Instead of configuring and maintaining separate External Agents for every AI coding CLI—each with separate session histories, warm-up times, and approval flags—**ACP Router** (`acp-router`) acts as a single ACP agent backed by a shared local daemon:

- **One Agent, Multiple Backends**: Pick the backend per thread before your first prompt, or switch models across backends mid-conversation while keeping a stable unified `sessionId`.
- **Shared Daemon & Process Pooling**: Long-lived `acp-router daemon` keeps one warm process per backend CLI across workspaces and windows (`internal/pool`), avoiding repeated cold starts.
- **Persistent Sessions & Cross-Backend Handoff**: Restore chats after restarts via native backend replay (`reference` mode) or local archives (`archive` mode), with automatic quoted context handoff when switching providers.
- **Linux FUSE Review Mode**: Optionally isolate agent edits inside per-session in-process copy-on-write FUSE mounts (`go-fuse`) with zero-cache live lower reads and send plain UTF-8 text diffs back to Zed's **Review Changes** panel (`connect --review`).
- **Unified Approvals, Tool Filtering, Images & Skills**: Configure `ask` / `edit` / `full` approvals across backends, hide noisy tool cards (`--hide-tools`), pass image attachments verbatim, and publish `.claude/skills/` as slash commands.

<p align="center">
  <img src="docs/assets/unified-model-selector.jpg" alt="Unified cross-backend model selector in Zed" width="420">
</p>

---

## Supported Backends

| Backend | `--backend` ID | Default Transport / Command | Command Override |
| --- | --- | --- | --- |
| [Claude Code](https://github.com/agentclientprotocol/claude-agent-acp) | `claude` | `claude-agent-acp` | `ACPCLI_CLAUDE_COMMAND` |
| [Codex](https://pkg.go.dev/github.com/afrase/codex-acp-go) | `codex` | Embedded Go adapter (`codex app-server`) | `ACPCLI_CODEX_COMMAND` |
| [Cursor](https://cursor.com/docs/cli/acp) | `cursor` | `agent acp` | `ACPCLI_CURSOR_COMMAND` |
| [Antigravity](https://antigravity.google/docs/cli/acp/) | `antigravity` | `agy acp` | `ACPCLI_ANTIGRAVITY_COMMAND` |
| [WorkBuddy Code](https://www.codebuddy.cn/docs/cli/acp) | `workbuddy` | `codebuddy --acp` | `ACPCLI_WORKBUDDY_COMMAND` |

Each provider reuses its own existing local login and credentials.

---

## Quick Start

### Prerequisites

- **OS**: **Linux** (native) or **Windows via WSL2** (real Linux kernel inside WSL2). **macOS** and **native Windows** (`.exe`) are **not yet supported** (`internal/review` currently depends on Linux `/dev/fuse`, `fusermount3`, and Linux `go-fuse` bindings)
- **Go 1.26+**, **Make**, and [Zed](https://zed.dev/docs/ai/external-agents) (or another ACP v1 client)
- At least one supported backend CLI installed and authenticated
- *(Optional, for FUSE Review)* `/dev/fuse` accessible and `fusermount3` installed (e.g. `sudo apt install fuse3` on Ubuntu/Debian/WSL2; see [FUSE Review Guide](docs/fuse-review.md) for WSL2 setup)

### 1. Build

```sh
git clone https://github.com/jiamadi/acprouter.git
cd acprouter
make build
```

This produces `./bin/acp-router`.

### 2. Start the Daemon

Start the daemon manually (disable prewarming with `--prewarm ""` for quick testing):

```sh
./bin/acp-router daemon --approval ask --prewarm ""
```

Or use the included helper script to build, replace any existing daemon on the target socket, and run in the background (logging to `logs/acpcli.log`):

```sh
bash start.sh
# Optional overrides:
ACPCLI_HISTORY=archive ACPCLI_PREWARM=codex bash start.sh
```

Wait until `logs/acpcli.log` shows `daemon listening`.

### 3. Configure Zed

Add a custom External Agent in Zed (`settings.json` under `agent_servers`, or see [config/zed-settings.json](config/zed-settings.json)):

```json
{
  "agent_servers": {
    "acp-router": {
      "type": "custom",
      "command": "/absolute/path/to/acprouter/bin/acp-router",
      "args": ["connect", "--backend", "cursor"]
    }
  }
}
```

### 4. Start Chatting

Open the **Agent Panel** in Zed, create an **acp-router** thread, choose a model from the **Model** selector, and send a prompt. You can inspect saved sessions from the terminal anytime:

```sh
./bin/acp-router session list
```

---

## Architecture at a Glance

```mermaid
flowchart LR
    Zed["Zed Agent Panel"] <-->|"ACP · stdio"| Connect["acp-router connect"]
    Connect <-->|"Unix socket"| Daemon["acp-router daemon"]
    Daemon --> Router["Per-Connection Session Router"]
    Router --> Store["Session Registry (JSON)"]
    Router -->|"Standard sessions"| Pool["Shared Backend Pool (1 per CLI)"]
    Router -->|"Review sessions"| Isolated["Dedicated Backend Process"]
    Isolated --> Overlay["In-Process COW FUSE (go-fuse)"]
    Workspace["Real Workspace"] -->|"Live zero-cache reads (lower)"| Overlay
    Overlay -->|"Turn-end upper diff"| Router
    Router -.->|"fs/write_text_file"| Zed
```

---

## Documentation

| Topic | English | 简体中文 |
| --- | --- | --- |
| Configuration, CLI Flags, Approvals, Skills & SSH | [docs/configuration.md](docs/configuration.md) | [docs/configuration.zh-CN.md](docs/configuration.zh-CN.md) |
| FUSE Review Workspace Guide | [docs/fuse-review.md](docs/fuse-review.md) | [docs/fuse-review.zh-CN.md](docs/fuse-review.zh-CN.md) |
| Architecture & Package Map | [docs/architecture.md](docs/architecture.md) | [docs/architecture.zh-CN.md](docs/architecture.zh-CN.md) |

---

## Roadmap

- [ ] **macOS & native Windows support**: Decouple Linux `go-fuse` build constraints so standard (non-Review) mode builds and runs on macOS/Windows, and implement macOS Review isolation (e.g. APFS `clonefile` + change sync or embedded loopback NFSv3 without requiring macFUSE) as well as native Windows path bridging / sandbox fallback.
- [ ] **Review mount reclamation & 7-day draft retention**: Persist unapplied text diffs, file baselines, and deletion records after disconnect; unmount temporary overlays cleanly; recover orphaned mounts on startup and expire stale drafts after 7 days.
- [ ] **Review FUSE lookup & path-resolution optimization**: Switch `cowNode.Lookup` hot path to `RLock` (upgrading only on new child creation or copy-up promotion) and short-circuit `resolveLocked` to `lower` once an ancestor directory is absent in `upper`.
- [ ] **WorkBuddy shared skills**: Discover user-invocable skills in `~/.agents/skills/` and register them in Zed's slash menu.
- [ ] **Architecture cleanup**:
  - Unify duplicate file-baseline/content/permission checks across Review writeback and patch export.
  - Unify backend connection setup, binding persistence, activation, and failure rollback across model switching and `session/replace_backend`.
  - Unify slash-menu listing and skill invocation resolution rules.
- [ ] **Lightweight FUSE workspace mount over SSH (`go-fuse`)**: Serve local project files remotely to Codex, Cursor, and Antigravity over SSH with project ignore rules.
- [ ] **Terminal ACP client (`acp-router chat`)**: Create and resume unified sessions directly from the terminal (`--resume <session-id>`), sharing backends, models, skills, and session state with Zed.
- [ ] **Remote CLI over SSH**: Connect to `ssh user@host` targets, auto-discover installed ACP adapters (starting with `codex-acp`), and bridge Zed's Agent Panel to remote repositories over SSH stdio.

---

## Development & Contributing

```sh
make vet
make test    # runs go test -race ./...
make build
```

When adding a new backend provider, implement a package under [`internal/providers/`](internal/providers/), register it in [`internal/providers/registry.go`](internal/providers/registry.go), and verify session creation, model configuration, streaming replies, and session resume.

---

## License

Released under the [MIT License](LICENSE).
