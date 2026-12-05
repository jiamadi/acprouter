# Configuration & CLI Reference

[English](configuration.md) | [简体中文](configuration.zh-CN.md)

This guide covers all `acp-router` CLI flags, environment variables, approval levels, provider command overrides, session history modes, workspace skills, SSH setups, and troubleshooting.

## 1. CLI Flags & Environment Variables

Run `./bin/acp-router --help`, `./bin/acp-router daemon --help`, or `./bin/acp-router connect --help` for the live flag list.

### Global Flags (before subcommand)

| Flag | Environment Variable | Default | Purpose |
| --- | --- | --- | --- |
| `--socket` | `ACPCLI_SOCKET` | `<parent of state-dir>/daemon.sock` | Unix socket path shared by `daemon` and `connect`. |
| `--state-dir` | `ACPCLI_STATE_DIR` | `<UserConfigDir>/acpcli/sessions` | Session registry directory (also used to derive `daemon.sock` when `--socket` is unset). |

### `daemon` Flags (after `daemon`)

| Flag | Environment Variable | Default | Purpose |
| --- | --- | --- | --- |
| `--approval` | `ACPCLI_APPROVAL` | `full` | Tool approval policy: `ask`, `edit`, `full` (or per-backend `id=level`). |
| `--history` | `ACPCLI_HISTORY` | `reference` | History mode: `reference` or `archive`. |
| `--prewarm` | — | `codex,cursor,antigravity,workbuddy` | Comma-separated backends to probe and warm on startup (`""` to skip). |
| `--review` | — | `false` | Enable Linux FUSE Review by default for connections. |

### `connect` Flags (after `connect`)

| Flag | Environment Variable | Default | Purpose |
| --- | --- | --- | --- |
| `--backend` | — | `claude` | Default backend for new sessions on this connection. |
| `--hide-tools` | `ACPCLI_HIDE_TOOLS` | empty (show all) | Comma-separated ACP tool kinds to hide from the client. |
| `--review` | — | inherits daemon | Override FUSE Review (`--review` or `--review=false`) for this connection. |

## 2. Backends & Command Overrides

| Backend | `--backend` Value | Default Command | Command Override (`JSON array`) |
| --- | --- | --- | --- |
| [Claude Code](https://github.com/agentclientprotocol/claude-agent-acp) | `claude` | `claude-agent-acp` | `ACPCLI_CLAUDE_COMMAND` |
| [Codex](https://pkg.go.dev/github.com/afrase/codex-acp-go) | `codex` | Embedded Go adapter spawning `codex app-server` | `ACPCLI_CODEX_COMMAND` |
| [Cursor](https://cursor.com/docs/cli/acp) | `cursor` | `agent acp` | `ACPCLI_CURSOR_COMMAND` |
| [Antigravity](https://antigravity.google/docs/cli/acp/) | `antigravity` | `agy acp` | `ACPCLI_ANTIGRAVITY_COMMAND` |
| [WorkBuddy Code](https://www.codebuddy.cn/docs/cli/acp) | `workbuddy` | `codebuddy --acp` | `ACPCLI_WORKBUDDY_COMMAND` |

- Put `ACPCLI_*_COMMAND` and `CODEX_PATH` in the `daemon` process environment.
- Example using an external Claude Code adapter:

```sh
ACPCLI_CLAUDE_COMMAND='["npx","-y","@agentclientprotocol/claude-agent-acp"]' \
  ./bin/acp-router daemon --approval ask --prewarm ""
```

## 3. Approval Policies

Set `--approval` on `daemon` (or `ACPCLI_APPROVAL`). Legacy `ACPCLI_SKIP_PERMISSIONS` (`false` → `ask`, `true` → `full`) is still honored if `--approval` / `ACPCLI_APPROVAL` is unset.

| Level | Value | Behavior |
| --- | --- | --- |
| Ask | `ask` | Tool permissions are forwarded to the ACP client for approval. |
| Edit | `edit` | Enables auto-edit mode where supported; other tool calls still prompt. |
| Full | `full` | Passes backend skip-permission flags/modes and auto-approves remaining `session/request_permission` calls at the router. |

Per-backend syntax is also supported (`agy` aliases `antigravity`):

```sh
./bin/acp-router daemon --approval antigravity=full,cursor=ask,codex=edit
```

| Backend | `edit` | `full` |
| --- | --- | --- |
| Antigravity | Mode `accept-edits` | `agy acp --dangerously-skip-permissions` + auto-approve |
| Cursor | `agent acp --auto-review` | `agent acp --force --trust` + auto-approve |
| Claude Code | Mode `acceptEdits` | Mode `bypassPermissions` + auto-approve |
| Codex | Mode `agent` | Mode `agent-full-access` + auto-approve |
| WorkBuddy Code | `--permission-mode acceptEdits` | Auto-approve at the router |

When `ACPCLI_*_COMMAND` is set, extra CLI flags are not appended automatically, while session modes and router auto-approval still apply.

## 4. Hiding Tool Cards (`--hide-tools`)

Pass `--hide-tools` after `connect` (or set `ACPCLI_HIDE_TOOLS` in Zed's agent `env`):

```json
"args": ["connect", "--hide-tools", "read,search,think"]
```

Valid kinds: `read`, `edit`, `delete`, `move`, `search`, `execute`, `think`, `fetch`, `switch_mode`, `other`. If a hidden tool requires user permission, its original tool card is revealed before the permission prompt appears.

## 5. Session History & Cross-Backend Switching

Inspect saved sessions from the terminal:

```sh
./bin/acp-router session list
./bin/acp-router --state-dir /path/to/sessions session list
```

History modes (`daemon --history`):
- **`reference` (default)**: Stores unified `sessionId`, `cwd`, native bindings, and per-turn indices; restores by stitching native backend replays (`session/load`).
- **`archive`**: Also archives user prompts and replayable events locally so chats can still replay if a native session becomes unavailable.

Model IDs are namespaced as `<backend>/<nativeModelId>` (for example `codex/gpt-5`). Switching models on the same backend keeps the native session; switching to another backend opens or resumes that backend's native session and injects recent unseen turns as quoted context. `session/replace_backend` is also available to open a fresh native session for a backend.

## 6. Workspace Skills

Place portable skills under `<workspace>/.claude/skills/<name>/SKILL.md`:

```markdown
---
name: review
description: Review workspace changes
argument-hint: "[directory or focus]"
---

Review changes in the current workspace. List reproducible issues, impact, and files.

Focus: $ARGUMENTS
```

Select `/review` from the slash menu or run `/review internal/api`. Supported placeholders: `$ARGUMENTS`, `$ARGUMENTS[N]`, `$N`, and `${CLAUDE_SKILL_DIR}`. Skills marked `user-invocable: false` or using Claude-specific execution fields (`context`, `hooks`, `allowed-tools`, `model`, `agent`, `` !` ``) are left to the native backend.

## 7. Zed SSH Remote Workspaces

Run `daemon` on the remote host as the workspace user, and point Zed's `command` to the remote absolute path of `acp-router`:

```sh
./bin/acp-router --socket /absolute/path/daemon.sock daemon --approval ask --prewarm ""
```

In Zed's `settings.json` (remote/SSH profile):

```json
{
  "agent_servers": {
    "acp-router": {
      "type": "custom",
      "command": "/absolute/path/to/acp-router/bin/acp-router",
      "args": ["--socket", "/absolute/path/daemon.sock", "connect", "--backend", "codex"]
    }
  }
}
```

## 8. Troubleshooting

- **Zed cannot connect to daemon**: Check `logs/acpcli.log` for `daemon listening`, verify both sides resolve the exact same `--socket` (note that changing `--state-dir` changes the default socket path), and ensure Zed points to the binary on the machine running the workspace.
- **Backend launch or switch fails**: Verify the backend CLI is on `PATH` for the user running `daemon`, check login status, inspect `logs/acpcli.log`, and open `dev: open acp logs` in Zed.
- **Codex `thread_active_writer`**: Another Codex client still holds a writer lock on that `threadId`. Close that thread in the other Codex App/CLI/IDE extension and retry, or run `codex fork <threadId>`.
- **Empty session list or restore failure**: Run `acp-router --state-dir ... session list` with the matching `--state-dir`. `reference` mode relies on the native backend retaining the session; use `daemon --history archive` if you need local replay archives.
