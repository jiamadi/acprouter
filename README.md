# ACP Router

ACP Router 是一个用 Go 编写的 Agent Client Protocol（ACP）代理，命令名为 `acpcli`。在 Zed 注册一个 External Agent，就能在 Agent Panel 中使用 Claude Code、Codex、Cursor 和 Antigravity，沿用各后端的登录、模型和权限设置。

- **按线程选择后端。** 在发送首条消息前选择后端，再使用它提供的模型、推理强度和模式。
- **用同一个会话 ID 续聊。** 代理保存统一会话与原生会话的对应关系。重启后可由原后端回放历史。
- **支持图片输入。** `initialize` 声明 `promptCapabilities.image`，Zed 的图片附件原样转给后端。当前模型不接受图片时，由后端返回错误。
- **共用工作区 Skill。** 将 `.claude/skills/` 下可移植的 Skill 发布为斜杠命令，例如 `/review`。

## 快速开始

需要 Go 1.26 或更新版本、Make、Zed，以及至少一个已安装并已登录的后端。下面以 Cursor 为例。

1. 在仓库根目录构建。

   ```sh
   make build
   ```

2. 在终端确认 `agent acp --help` 可用，并按 Cursor 的流程完成登录。其他后端的启动命令见[后端配置](#后端配置)。

3. 在 Zed 打开 **Agent Settings → External Agents → Add Agent → Add Custom Agent**。将下面的条目合并到 Zed 设置，把 `command` 改为编译产物的绝对路径。 [Zed External Agents 文档](https://zed.dev/docs/ai/external-agents)

   ```json
   {
     "agent_servers": {
       "acpcli": {
         "type": "custom",
         "command": "/absolute/path/to/acpcli/bin/acpcli",
         "args": ["--backend", "cursor", "--approval", "full"]
       }
     }
   }
   ```

4. 在 Agent Panel 新建 **acpcli** 线程。首轮发送前可用 **Backend** 切换后端。如果工具栏折叠了其他配置，可在溢出菜单中找 **Backend**。

无子命令时，acpcli 通过 stdin/stdout 提供 ACP v1。普通终端中可用 `./bin/acpcli --help` 查看参数。使用 `make build` 生成的二进制时，代理诊断日志写入项目的 `logs/acpcli.log`。

## 后端配置

| 后端 | `--backend` | 默认启动命令 | 命令覆盖 |
| --- | --- | --- | --- |
| [Claude Code](https://github.com/agentclientprotocol/claude-agent-acp) | `claude` | `claude-agent-acp` | `ACPCLI_CLAUDE_COMMAND` |
| [Codex](https://pkg.go.dev/github.com/afrase/codex-acp-go) | `codex` | 内嵌 Go ACP 适配器启动 `codex app-server` | `ACPCLI_CODEX_COMMAND` |
| [Cursor](https://cursor.com/docs/cli/acp) | `cursor` | `agent acp` | `ACPCLI_CURSOR_COMMAND` |
| [Antigravity](https://antigravity.google/docs/cli/acp/) | `antigravity` | `agy acp` | `ACPCLI_ANTIGRAVITY_COMMAND` |

省略 `--backend` 时默认使用 Claude Code。各后端沿用自己的凭据。请先按对应 CLI 或 ACP 适配器的文档完成登录。

审批层级由 acpcli 统一选择，再按后端各自的方式生效。`--approval` 可写在 Zed 的 `args` 里，也可用环境变量 `ACPCLI_APPROVAL`。默认是 `full`（全部授权）。未显式设置时，仍兼容旧开关 `ACPCLI_SKIP_PERMISSIONS`：`false` 等同 `ask`，`true` 等同 `full`。自动允许时选后端给出的第一个 allow 选项，后端没有 allow 选项的请求仍交给客户端。

| 层级 | 取值 | 行为 |
| --- | --- | --- |
| 询问 | `ask` | 工具调用仍交给客户端审批 |
| 自动编辑 | `edit` | 能自动改文件的后端切到对应模式；其余调用仍审批 |
| 全部授权 | `full` | 后端能跳过审批的加上自己的参数或模式，其余 `session/request_permission` 由 acpcli 自动允许 |

一个值作用到全部后端，例如 `--approval full`。也可以按后端分开写：`--approval antigravity=full,cursor=ask,codex=edit`。`agy` 是 `antigravity` 的别名，`全部授权` 与 `full` 相同。

| 后端 | 自动编辑 | 全部授权 |
| --- | --- | --- |
| Antigravity | 会话模式 `accept-edits` | `agy acp --dangerously-skip-permissions`，并自动允许剩余审批 |
| Cursor | `agent acp --auto-review` | `agent acp --force --trust`，并自动允许剩余审批 |
| Claude Code | 会话模式 `acceptEdits` | 会话模式 `bypassPermissions`，并自动允许剩余审批 |
| Codex | 会话模式 `agent` | 会话模式 `agent-full-access`，并自动允许剩余审批 |

`ACPCLI_*_COMMAND` 已显式指定启动命令时，不再追加参数；层级里的会话模式和自动允许仍然生效。常驻服务要在 `acpcli daemon` 的启动参数里带上 `--approval`，只写在 `connect` 的参数里不会作用到后端进程。

Codex 默认使用内嵌的 Go ACP 适配器。运行机器需要已安装并登录的 `codex`，可通过 `CODEX_PATH` 指定可执行文件。使用 Zed SSH 工作区时，acpcli 在远端启动 `codex app-server`。已有的 `ACPCLI_CODEX_COMMAND` 仍优先使用，可显式切回外部适配器。

命令覆盖的值是 JSON 数组，第一项为可执行文件，其余项为参数。例如，可在 Zed 的 `agent_servers.acpcli.env` 中加入以下配置，再将 `--backend` 设为对应后端。若 Zed 找不到 `npx` 或其他可执行文件，可在数组中使用绝对路径。

```json
{
  "ACPCLI_CLAUDE_COMMAND": "[\"npx\",\"-y\",\"@agentclientprotocol/claude-agent-acp\"]",
  "ACPCLI_CODEX_COMMAND": "[\"npx\",\"-y\",\"@agentclientprotocol/codex-acp\"]"
}
```

ACP 模型 ID 使用 `<后端>/<原生模型 ID>`，例如 `codex/gpt-6.2-sol`。面板使用后端提供的显示名称，模型和推理档位依实际安装版本和账户而定。 [ACP 会话配置协议](https://agentclientprotocol.com/protocol/v1/session-config-options)

### 保留已启动的后端

在 Zed 的启动参数中添加 `--keep-backends-warm`，例如 `["--backend", "cursor", "--approval", "full", "--keep-backends-warm"]`。每条线程按需启动后端。首条消息前切走时保留连接，切回已启动的后端会复用原生会话和配置。关闭线程或 ACP 连接时回收进程。默认关闭此选项，切换后会回收旧后端。

## 常驻服务

在运行后端的机器上启动一个服务。例如，在 Zed SSH 工作区中，在远端主机执行：

```sh
./bin/acpcli --backend codex --approval full --keep-backends-warm daemon --prewarm codex,cursor,antigravity
```

让服务在你使用 Zed 期间持续运行。将 Zed 自定义 Agent 的 `command` 指向同一个绝对路径，`args` 设为 `["connect"]`。Zed 仍通过 stdio 使用 ACP，桥接进程将消息转发到 Unix socket。默认 socket 位于状态目录的上一级，文件名为 `daemon.sock`。如需指定其他路径，可在服务和桥接进程两端使用同一个 `--socket` 或 `ACPCLI_SOCKET`。

每个 daemon 为每种后端保留一个 ACP 运行实例。不同工作区在同一实例中创建独立会话，活动工具和 MCP 服务可产生各自的子进程。共享连接向后端声明 ACP 基础客户端能力，支持核心审批。

在 Zed 的 **Model** 菜单直接选择带 `codex-`、`cursor-` 或 `agy-` 前缀的模型。daemon 合并已预热后端的真实模型列表，并在选中后更新该后端的推理强度和模式。同后端换模型会继续使用原生会话。跨后端切换会打开或恢复目标原生会话，在下一条提示附上近期尚未交接的对话文本。统一会话 ID 保持稳定，执行中或等待审批时需先结束或取消当前回合。

daemon 默认预热 Codex、Cursor 和 Antigravity。可用 `--prewarm` 指定名单或传入空值关闭预热。预热时，daemon 在开始处理客户端请求前完成握手，并为指定后端创建并释放一条临时空会话，提前支付首次建会话的启动开销。日志出现 `daemon listening` 后即可连接。预热失败的原因写入日志，其他后端仍可用。

客户端断开会关闭其活动会话，daemon 和共享后端继续运行，已保存的聊天可重新加载。活动回合与待审批请求的断线重接属于后续工作。

## 会话管理

acpcli 提供 `session/new`、`session/list`、`session/load` 和 `session/close`。也可以在终端以 JSON 查看会话注册表。

```sh
./bin/acpcli session list
./bin/acpcli --state-dir /path/to/sessions session list
```

注册表默认位于系统用户配置目录下的 `acpcli/sessions`，可通过 `--state-dir` 或 `ACPCLI_STATE_DIR` 指定。恢复时，客户端提供原始工作区和本次连接需要的 MCP 配置。

用 `--history reference|archive` 或 `ACPCLI_HISTORY` 选择保存方式。daemon 模式在启动 daemon 时设置。

- `reference`（默认）保存统一会话 ID、工作区和原生会话绑定。daemon 额外保存每轮归属和各后端的同步进度，恢复时按全局轮次拼接各后端的原生回放。后端需要保留原生会话并能完整回放用户提示。
- `archive` 在索引之外，还保存通过 acpcli 发送的用户输入和收到的可回放事件，包括回复、工具调用和计划。已有完整归档时，原生会话暂时不可用也能回放。活动工具和审批请求仍由原后端持有。

切换模型时，acpcli 优先复用已连接的后端，其次恢复登记的原生会话，首次使用才创建。切换成功后，下一条提示只附上目标后端尚未收到的最近对话，统一会话 ID 保持不变。daemon 在发给后端的提示里携带轮次标记，以便恢复时准确拼接并移除交接文本。旧会话仍可按最后保存的后端恢复，该版本之前的跨后端历史缺少全局轮次索引。

daemon 也提供显式的 `session/replace_backend` 扩展请求，接收 `sessionId` 和带后端前缀的 `modelId`。它为指定后端创建新的原生会话，旧历史索引仍指向原会话。

关闭会话连接后，注册记录仍可用于查找。历史回放要求原后端支持 `session/load`，并且仍保留对应会话。使用独立 stdio 模式时，首轮发送后如需更换后端，请新建线程。daemon 模式支持跨后端交接。 [ACP 会话恢复协议](https://agentclientprotocol.com/protocol/v1/session-setup)

## 工作区 Skill

在工作区创建 `.claude/skills/review/SKILL.md`。

```markdown
---
name: review
description: 审查工作区代码变更
argument-hint: "[目录或审查重点]"
---

审查当前工作区的代码变更。列出可复现的问题、影响和涉及的文件。

审查重点：$ARGUMENTS
```

新建线程后，在斜杠菜单中选 `/review`，或输入 `/review internal/api`。代理将可移植的 Skill 正文和参数作为文本发送给后端。支持 `$ARGUMENTS`、按空白拆分的 `$ARGUMENTS[N]` 和 `$N`，以及 `${CLAUDE_SKILL_DIR}`。

自动发现由后端处理。标记为 `user-invocable: false` 的 Skill，以及依赖 Claude 专有执行语义的 Skill，由原生后端按其能力处理。

## 项目状态

- **真实 ACP 链路已验证**。本地 Codex 和 Cursor 完成了模型配置、流式对话、代理重启、历史回放和续聊。Claude Code 和 Antigravity 已通过会话创建和配置读取验证。
- **自动化回归已覆盖**。模拟 ACP 后端覆盖后端切换、Skill 展开、配置刷新、审批拒绝、取消和恢复。
- **待验收与后续工作**。原版 Zed 面板端到端验证、后台任务的断线接管及远程客户端共享会话。

### 排查后端切换

`logs/acpcli.log` 记录默认后端、常驻选项、切换请求、启动或复用结果、失败原因和耗时。可在运行代理的机器上用 `tail -f logs/acpcli.log` 看实时日志，在 Zed 中用 `dev: open acp logs` 对照 `session/set_config_option` 的请求与响应。 [Zed ACP 调试文档](https://zed.dev/docs/ai/external-agents#debugging)

## 待办

- [ ] **面向 Agent CLI 的轻量 FUSE 项目挂载。** 本机提供指定项目目录的文件服务，远端用 Go 的 `go-fuse` 把目录挂载给 Codex、Cursor 和 Antigravity，传输走 SSH。第一版覆盖目录查找与枚举、属性查询、读写、截断、创建、删除和重命名，并支持按项目配置排除构建产物和依赖目录。文件操作限制在导出的项目根目录内，暂未实现的文件语义显式返回错误。验收时用真实 CLI 验证搜索、读改代码、原子保存和断线报错。Shell、Git 和构建仍在 CLI 所在的远端执行。 [go-fuse](https://github.com/hanwen/go-fuse) · [Linux FUSE](https://docs.kernel.org/filesystems/fuse/fuse.html)
- [ ] **终端 Agent CLI。** 新增 `acpcli chat`，支持用 `acpcli --backend codex chat` 创建会话、用 `acpcli chat --resume <session-id>` 恢复会话。终端作为 ACP 客户端接入现有会话服务，负责输入、流式输出、审批交互和 Ctrl+C 取消。后端选择、模型配置、Skill 和会话注册表与 Zed 共用。第一版验收包括在终端运行 `/review`、处理审批及取消，并在原入口退出后用同一会话 ID 从终端或 Zed 续聊。同一活动会话的多客户端控制和后台常驻留待后续实现。
- [ ] **通过 SSH 使用远端 CLI。** 接受 `ssh user@host` 形式的连接配置，支持交互式密码认证和 SSH 密钥。连接后，发现该远端用户已安装的 ACP 适配器，首批支持 `codex-acp`。在服务器上的目标仓库启动适配器，沿用该用户的 Codex 登录、配置和权限。Zed 继续使用原有 Agent Panel，acpcli 通过 SSH 的标准输入输出双向转发 ACP。文件操作和命令执行发生在远端仓库，服务器只需开放 SSH，无需另外开放 Codex 端口。 [codex-acp 文档](https://github.com/agentclientprotocol/codex-acp) · [Zed 远程开发](https://zed.dev/docs/remote-development)

## 开发与贡献

```sh
make test
make vet
make build
```

| 目录 | 职责 |
| --- | --- |
| [`main.go`](main.go) | CLI 参数、stdio 入口和本地会话列表 |
| [`internal/acp`](internal/acp) | JSON-RPC 消息、连接及在途请求 |
| [`internal/backend`](internal/backend) | 后端子进程、ACP 握手及原生会话创建和恢复 |
| [`internal/providers`](internal/providers) | 各 CLI 独立的启动定义、适配器注册及命令覆盖 |
| [`internal/session`](internal/session) | 会话路由、生命周期、状态持久化、回合取消及事件转发 |
| [`internal/skill`](internal/skill) | Skill 文件解析、命令目录及参数展开 |

新增 CLI 适配时，在 `internal/providers` 中定义入口并注册，然后验证会话创建、模型配置、流式回复和恢复。报告问题时，请附上操作系统、Go 版本、ACP 客户端、后端 CLI 或适配器版本、复现步骤和脱敏日志。

## 许可证

仓库尚未指定开源许可证。
