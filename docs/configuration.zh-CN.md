# 配置与 CLI 参数指南

[English](configuration.md) | [简体中文](configuration.zh-CN.md)

本文档汇总 `acp-router` 的全部 CLI 参数、环境变量、审批策略、后端命令覆盖、会话历史、工作区 Skill、SSH 远程配置与常见问题排查。

## 1. CLI 参数与环境变量

运行 `./bin/acp-router --help`、`./bin/acp-router daemon --help` 或 `./bin/acp-router connect --help` 可查看当前版本完整参数列表。

### 全局参数（写在子命令之前）

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `--socket` | `ACPCLI_SOCKET` | `<state-dir 上级目录>/daemon.sock` | `daemon` 监听与 `connect` 连接共用的 Unix socket 路径。 |
| `--state-dir` | `ACPCLI_STATE_DIR` | `<UserConfigDir>/acpcli/sessions` | 会话注册表目录；未传 `--socket` 时也用于推导默认 `daemon.sock`。 |

### `daemon` 子命令参数（写在 `daemon` 之后）

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `--approval` | `ACPCLI_APPROVAL` | `full` | 工具审批策略：`ask`、`edit`、`full`（或按后端 `id=level`）。 |
| `--history` | `ACPCLI_HISTORY` | `reference` | 会话历史存储方式：`reference` 或 `archive`。 |
| `--prewarm` | — | `codex,cursor,antigravity,workbuddy` | 启动时并发预热的后端列表，传 `""` 跳过。 |
| `--review` | — | `false` | 默认为连接启用 Linux FUSE Review。 |

### `connect` 子命令参数（写在 `connect` 之后）

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `--backend` | — | `claude` | 当前连接新建线程时的默认后端。 |
| `--hide-tools` | `ACPCLI_HIDE_TOOLS` | 空（全部显示） | 逗号分隔的要隐藏的 ACP 工具类别。 |
| `--review` | — | 沿用 daemon | 覆盖当前连接的 FUSE Review 开关（`--review` 或 `--review=false`）。 |

## 2. 后端定义与命令覆盖

| 后端 | `--backend` 取值 | 默认启动命令 | 命令覆盖（`JSON 数组`） |
| --- | --- | --- | --- |
| [Claude Code](https://github.com/agentclientprotocol/claude-agent-acp) | `claude` | `claude-agent-acp` | `ACPCLI_CLAUDE_COMMAND` |
| [Codex](https://pkg.go.dev/github.com/afrase/codex-acp-go) | `codex` | 内嵌 Go 适配器启动 `codex app-server` | `ACPCLI_CODEX_COMMAND` |
| [Cursor](https://cursor.com/docs/cli/acp) | `cursor` | `agent acp` | `ACPCLI_CURSOR_COMMAND` |
| [Antigravity](https://antigravity.google/docs/cli/acp/) | `antigravity` | `agy acp` | `ACPCLI_ANTIGRAVITY_COMMAND` |
| [WorkBuddy Code](https://www.codebuddy.cn/docs/cli/acp) | `workbuddy` | `codebuddy --acp` | `ACPCLI_WORKBUDDY_COMMAND` |

- `ACPCLI_*_COMMAND` 和 `CODEX_PATH` 应放在 `daemon` 进程环境中。
- 例如改用外部 Claude Code 适配器启动：

```sh
ACPCLI_CLAUDE_COMMAND='["npx","-y","@agentclientprotocol/claude-agent-acp"]' \
  ./bin/acp-router daemon --approval ask --prewarm ""
```

## 3. 审批策略

在 `daemon` 上通过 `--approval` 或 `ACPCLI_APPROVAL` 指定（未设置时仍兼容旧变量 `ACPCLI_SKIP_PERMISSIONS`：`false` 等同 `ask`，`true` 等同 `full`）：

| 层级 | 取值 | 行为 |
| --- | --- | --- |
| 询问 | `ask` | 工具权限请求全部交给 ACP 客户端审批。 |
| 自动编辑 | `edit` | 支持的后端切到自动改文件模式，其余工具仍询问。 |
| 全部授权 | `full` | 后端附加跳过审批参数/模式，其余 `session/request_permission` 由路由器自动允许。 |

支持按后端分别设置（`agy` 是 `antigravity` 的别名）：

```sh
./bin/acp-router daemon --approval antigravity=full,cursor=ask,codex=edit
```

| 后端 | `edit` | `full` |
| --- | --- | --- |
| Antigravity | 会话模式 `accept-edits` | `agy acp --dangerously-skip-permissions` + 自动允许 |
| Cursor | `agent acp --auto-review` | `agent acp --force --trust` + 自动允许 |
| Claude Code | 会话模式 `acceptEdits` | 会话模式 `bypassPermissions` + 自动允许 |
| Codex | 会话模式 `agent` | 会话模式 `agent-full-access` + 自动允许 |
| WorkBuddy Code | `--permission-mode acceptEdits` | 由路由器自动允许 |

当设置 `ACPCLI_*_COMMAND` 时不会再追加 CLI 参数，但会话模式和路由器侧自动允许依然生效。

## 4. 隐藏工具卡（`--hide-tools`）

在 `connect` 后传 `--hide-tools`，或在 Zed 配置的 `env` 中设置 `ACPCLI_HIDE_TOOLS`：

```json
"args": ["connect", "--hide-tools", "read,search,think"]
```

合法类别：`read`、`edit`、`delete`、`move`、`search`、`execute`、`think`、`fetch`、`switch_mode`、`other`。如果某个被隐藏的工具需要用户审批，会在弹出审批前先揭示其原始工具卡。

## 5. 会话历史与跨后端切换

在终端检查会话注册表：

```sh
./bin/acp-router session list
./bin/acp-router --state-dir /path/to/sessions session list
```

历史模式（`daemon --history`）：
- **`reference`（默认）**：保存统一 `sessionId`、`cwd`、原生绑定和轮次索引，恢复时按全局轮次拼接后端原生回放（`session/load`）。
- **`archive`**：额外在本地保存用户输入与可回放事件；即便原后端会话暂不可用也能离线回放。

模型 ID 统一使用 `<后端>/<原生模型 ID>`（例如 `codex/gpt-5`）。同后端换模型沿用原生会话；跨后端切换会打开或恢复目标原生会话，并在下一条提示词前注入目标后端尚未收到的近期对话上下文。也可使用 `session/replace_backend` 为指定后端开启新的原生会话。

## 6. 工作区 Skill

在 `<工作区>/.claude/skills/<name>/SKILL.md` 创建可移植 Skill：

```markdown
---
name: review
description: 审查工作区代码变更
argument-hint: "[目录或审查重点]"
---

审查当前工作区的代码变更。列出可复现的问题、影响和涉及的文件。

审查重点：$ARGUMENTS
```

可在斜杠菜单选 `/review` 或输入 `/review internal/api`。支持 `$ARGUMENTS`、`$ARGUMENTS[N]`、`$N` 和 `${CLAUDE_SKILL_DIR}`。标注 `user-invocable: false` 或使用 Claude 专有执行字段（`context`、`hooks`、`allowed-tools`、`model`、`agent`、正文含 `` !` ``）的 Skill 交由原生后端处理。

## 7. Zed SSH 远程工作区

在远端主机以工作区用户启动 `daemon`，Zed 中的 `command` 填远端二进制的绝对路径：

```sh
./bin/acp-router --socket /absolute/path/daemon.sock daemon --approval ask --prewarm ""
```

远端 Zed 配置示例：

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

## 8. 常见问题排查

- **Zed 连不上 daemon**：查看 `logs/acpcli.log` 是否有 `daemon listening`，核对两端 `--socket` 是否一致（注意修改 `--state-dir` 会改变默认 socket 路径），并确认 Zed 指向工作区所在机器上的二进制。
- **后端启动或切换失败**：确认后端 CLI 在启动 `daemon` 用户的 `PATH` 中且已完成登录；查看 `logs/acpcli.log` 以及 Zed 的 `dev: open acp logs`。
- **Codex 报 `thread_active_writer`**：另一个 Codex 客户端仍持有该 `threadId` 的写锁。关闭原会话后重试，或在 Codex CLI 运行 `codex fork <threadId>`。
- **会话列表为空或恢复失败**：用相同 `--state-dir` 执行 `acp-router session list` 核对记录；`reference` 模式依赖原后端保留会话并支持 `session/load`，需要本地完整留存请启用 `daemon --history archive`。
