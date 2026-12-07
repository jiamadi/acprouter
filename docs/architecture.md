# ACP Router Architecture

[English](architecture.md) | [简体中文](architecture.zh-CN.md)

This document explains `acp-router`'s directory layout, package boundaries, key call chains, and design trade-offs. For quick setup see [README](../README.md); for CLI flags and provider configuration see [Configuration Guide](configuration.md).

## 1. Overview & Process Topology

`acp-router` is an ACP (Agent Client Protocol) router written in Go:

- Exposes a single External Agent to ACP clients such as Zed.
- Manages and multiplexes multiple backends (Claude Code, Codex, Cursor, Antigravity, WorkBuddy Code).
- Persists unified session IDs mapped to per-backend native session IDs and cross-backend handoff state.
- Optionally isolates turns in a Linux FUSE overlay workspace and writes reviewed text diffs back to the client.

Runtime processes are split into two layers:

```text
Zed (ACP client)
  └─ acp-router connect        One per client connection; bridges stdio ↔ Unix socket
       └─ acp-router daemon    Long-lived service holding pools, session routers, and FUSE mounts
            ├─ pool            Standard sessions: one shared process per backend type
            └─ backend.Process Review sessions: one dedicated process per active backend session
```

## 2. Directory Layout

```text
.
├── cmd/acp-router/          CLI entry point, daemon/connect/session subcommands, logging
├── internal/
│   ├── acp/                 ACP JSON-RPC message types and newline-delimited Peer
│   ├── backend/             Adapter process spawning, transport, native session setup
│   ├── providers/           Backend registry and unified approval policies
│   │   ├── claude/          Claude Code adapter definition
│   │   ├── codex/           Codex adapter definition (embedded Go ACP)
│   │   ├── cursor/          Cursor adapter definition
│   │   ├── antigravity/     Antigravity adapter definition
│   │   └── workbuddy/       WorkBuddy Code adapter definition
│   ├── daemon/              Unix socket listener, per-connection wiring, prewarming
│   ├── pool/                Shared backend process pool and native sessionId routing
│   ├── session/             Per-connection router, session state machine, history, config
│   ├── review/              FUSE overlay workspace, path translation, turn diff & writeback
│   └── skill/               SKILL.md discovery, slash command catalog, argument expansion
├── docs/                    Bilingual architecture, configuration, and FUSE Review docs
├── config/                  Sample Zed agent_servers configuration
├── Makefile                 Build, test (-race), vet, clean
└── start.sh                 Helper script to build and restart the background daemon
```

## 3. Package Responsibilities

### 3.1 `cmd/acp-router/` — CLI Entry Point

Parses flags, selects execution mode, initializes logging, and resolves the session store path. Business logic lives under `internal/`.

| File | Responsibility |
| --- | --- |
| `main.go` | Defines global flags (`--socket`, `--state-dir`) and `daemon` / `connect` / `session list` subcommands; `compatibleArgs` accepts legacy single-dash flags; `openStore` defaults to `~/.config/acpcli/sessions`. |
| `daemon.go` | `socketPath` derives `daemon.sock` from `--state-dir` when `--socket` is unset; `serveDaemon` prepares daemon options and calls `daemon.ServeBackends`; `connectClient` packs per-connection overrides and calls `daemon.Connect`. |
| `logging.go` | Writes logs to `<repo-root>/logs/acpcli.log` derived from executable path, prefixed with PID. |

### 3.2 `internal/acp/` — Protocol & Peer

Pure JSON-RPC transport layer with zero knowledge of sessions, backends, or files.

| File | Responsibility |
| --- | --- |
| `message.go` | Generic `Object` / `Raw` / `Decode` helpers, `Message` / `Error` / `ReplyMessage`, and `AutoApproveResult` (selects the first `allow*` option). |
| `peer.go` | Newline-delimited JSON endpoint with incrementing request IDs, pending-call map, `Call` / `Start` timeouts, and `SendOrdered` (runs an unlock callback inside the write lock before emitting messages so unlocking and replying are atomic). |

### 3.3 `internal/backend/` — Backend Processes & Native Sessions

Turns a `backend.Definition` into a running `acp.Peer` and handles ACP v1 initialization and native session creation/loading.

| File | Responsibility |
| --- | --- |
| `process.go` | `Definition` (`ID`, `Name`, `Command` or `Run`, `Approvals`); `Start` spawns external child processes when `Command` is set or runs in-process Go adapters over `net.Pipe` otherwise; `Serve` reads until EOF and waits for exit. |
| `session.go` | `OpenSession` runs `initialize` (protocol version 1, 30s timeout) followed by `session/new` or `session/load`, invoking `beforeReplay` ahead of reply so replay updates are captured. |

### 3.4 `internal/providers/` — Provider Registry & Approval Policies

Centralizes supported backends, command overrides (`ACPCLI_<ID>_COMMAND`), and how `ask` / `edit` / `full` map to CLI flags, session modes, or router auto-approval.

| Package / File | Responsibility |
| --- | --- |
| `registry.go` | Registers `claude`, `codex`, `cursor`, `antigravity`, and `workbuddy`; applies `ACPCLI_*_COMMAND` JSON-array overrides and approval policies. |
| `approval.go` | Resolves `--approval` > `ACPCLI_APPROVAL` > legacy `ACPCLI_SKIP_PERMISSIONS` > `full`; supports global levels or `id=level` pairs (`agy` aliases `antigravity`). |
| `claude/` | `claude-agent-acp`; `edit` → `acceptEdits` mode, `full` → `bypassPermissions` mode + auto-approve. |
| `codex/` | Embedded `codex-acp-go` spawning `codex app-server` (supports `CODEX_PATH`); `edit` → `agent`, `full` → `agent-full-access` + auto-approve. |
| `cursor/` | `agent acp`; `edit` → `--auto-review`, `full` → `--force --trust` + auto-approve. |
| `antigravity/` | `agy acp`; `edit` → `accept-edits` mode, `full` → `--dangerously-skip-permissions` + auto-approve. |
| `workbuddy/` | `codebuddy --acp`; `edit` → `--permission-mode acceptEdits`, `full` → auto-approve. |

### 3.5 `internal/daemon/` — Unix Socket Service & Connection Wiring

| File | Responsibility |
| --- | --- |
| `service.go` | `ServeBackends` checks FUSE prerequisites when Review is enabled, builds one `pool.Pool` per backend, populates `ModelCatalog`, runs `prewarmBackends` before accepting clients, and hands each connection to `session.Serve` (pooled definitions for standard sessions, unpooled definitions for Review sessions). |
| `socket.go` | `Serve` creates `0700` dir and `0600` Unix socket; `readClientOptions` parses optional NUL-prefixed JSON overrides (`backend`, `hideTools`, `review`); `Connect` and `Dial` bridge stdio to the socket. |

### 3.6 `internal/pool/` — Shared Backend Process Pool

Shares one long-lived process per backend type across clients while isolating native sessions by `nativeSessionId`.

| File | Responsibility |
| --- | --- |
| `pool.go` | Lazily starts the shared process (`initialize` with baseline `{}` capabilities), auto-restarts if it exits, exposes a synthetic `Definition()` over `net.Pipe`, and caches `configOptions` in `Catalog()`. |
| `shared.go` | Maintains `owners[nativeSessionId] -> *attachment`; routes notifications and callbacks by `sessionId`; serializes `session/new` / `session/load` via `openSlot` while buffering startup metadata; disconnects slow clients (128-batch queue) rather than stalling the shared read loop; cancels/closes owned native sessions on client disconnect. |
| `prewarm.go` | `Prewarm` / `DiscoverCatalog` opens a short-lived session in a temporary directory to warm the backend and populate the model catalog. |

### 3.7 `internal/session/` — Session Router & State Machine

The orchestration core of `acp-router`. See `internal/session/doc.go` for per-file details across all 17 files:

- **Connection & dispatch**: `serve.go`, `router.go`, `requests.go`, `pending.go`
- **Lifecycle & persistence**: `lifecycle.go`, `session_store.go`
- **Backend selection & config/models**: `backend_session.go`, `backend_selection.go`, `config.go`, `models.go`
- **Turns, events, history, handoff, skills, tool filter**: `turn.go`, `events.go`, `review_stream.go`, `history.go`, `handoff.go`, `skills.go`, `toolfilter.go`

### 3.8 `internal/review/` — FUSE Overlay Workspace & Writeback

See [FUSE Review Guide](fuse-review.md) for user-facing details.

| File | Responsibility |
| --- | --- |
| `fuse.go` | Implements the in-process copy-on-write FUSE filesystem via `go-fuse/v2`: live zero-cache lower reads from `source`, isolated writes/whiteouts in `upper`. |
| `workspace.go` | Checks Linux/`fusermount3`/`/dev/fuse`; manages `Open` / `OpenKeyed` mounts and cleanup; rejects symlinks/special files; enforces 8 MiB text limit; excludes `.git`, `node_modules`, `.venv`. |
| `protocol.go` | Recursively rewrites paths (including `file://` URIs and embedded paths) via `ToBackend` / `ToClient`; handles `RewriteText` across streaming chunks and `FileRequest` (`fs/read_text_file` / `fs/write_text_file`). |
| `turn.go` | `Begin` reconciles `refresh` entries out of `upper` and captures `real`/`upper`/dirty baselines; `Finish` diffs `upper`, auto-merges non-overlapping text conflicts, sends UTF-8 edits via `fs/write_text_file`, removes deleted files directly, and exports patches on overlapping conflicts. |
| `patch.go` | Generates unified diff patches in the system temp dir for manual `git apply`. |
| `git.go` | Clears stale `upper/.git` overrides on `Begin`, and syncs `.git` updates back on `Finish` only for repositories whose `.git` actually changed in the overlay. |
| `device_unix.go` / `device_other.go` | Platform helpers for device comparison, directory permissions, and `flock`. |

### 3.9 `internal/skill/` — Workspace Skills

| File | Responsibility |
| --- | --- |
| `load.go` | Scans `<cwd>/.claude/skills/<name>/SKILL.md` (`^[a-z0-9]+(-[a-z0-9]+)*$`); parses YAML frontmatter; skips Claude-specific skills (`context`, `hooks`, `allowed-tools`, `model`, `agent`, `` !` ``). |
| `catalog.go` | Exposes `Catalog.Commands()` with name, description, and argument hint. |
| `expand.go` | Expands `/name args`, replacing `$ARGUMENTS`, `$ARGUMENTS[N]`, `$N`, and `${CLAUDE_SKILL_DIR}`. |

## 4. Key Call Chains

### Connection Setup

```text
Zed → cmd/acp-router connect
     → daemon.Connect (optional NUL-prefixed ClientOptions)
     → Unix socket
     → daemon.Serve accept
     → session.Serve (one router per connection)
```

### Prompt Turn

```text
session/prompt
  → validate backend, unprefix model ID, expand skill
  → record turn, inject [acpcli session <id> turn <n>] marker (+ handoff context), save binding
  → (Review) Begin snapshot + rewrite paths to mount
  → backend session/prompt
  → stream notifications through events.go (rewrite paths, filter tools, archive, forward)
  → (Review) Finish diff + fs/write_text_file writeback (+ syncGit)
  → mark turn complete and update handoff state
```

### Model / Backend Switch

```text
session/set_config_option(acpcli/model = backend/model)
  → open or reuse target backend session
  → apply native model ID on target backend
  → save binding, activate connection, return unified config snapshot
```

## 5. Dependency Direction

```text
cmd/acp-router
  └── daemon
        ├── providers ──> backend
        ├── pool ──────> backend ──> acp
        ├── review ────> acp
        └── session
              ├── acp
              ├── backend
              ├── pool (via daemon-injected Definition)
              ├── review
              └── skill
```

Invariants:
- `acp` has no internal dependencies.
- `skill` depends only on the standard library and `yaml.v3`.
- `review` depends only on `acp` and OS primitives.
- `providers` constructs `backend.Definition` values without spawning processes.

## 6. Maintenance Notes

1. **Standard pools vs. Review isolation**: Standard sessions share one backend process per provider to eliminate cold-start latency; Review sessions require dedicated per-session processes because backend tools inherit process `cwd`. Preserve this separation when editing connection wiring.
2. **History turn markers**: Cross-backend session restoration relies on `[acpcli session <id> turn <n>]` markers injected in `markPrompt` and parsed by `indexReplay`.
3. **Skill discovery & syntax**: Currently only `<cwd>/.claude/skills` is scanned (not `~/.agents/skills`), and `expandSkill` inspects only the first text block.
4. **Testing**: Run `make test` (`go test -race ./...`). Live FUSE mount tests require Linux, `/dev/fuse`, and `fusermount3`.
