# ACP Router

ACP Router 是一个用 Go 编写的 Agent Client Protocol（ACP）代理，命令名为 `acp-router`。在 Zed 注册一个 External Agent，就能在 Agent Panel 中使用 Claude Code、Codex、Cursor 和 Antigravity，沿用各后端的登录、模型和权限设置。

- **按线程选择后端。** 在发送首条消息前选择后端，再使用它提供的模型、推理强度和模式。
- **用同一个会话 ID 续聊。** 代理保存统一会话与原生会话的对应关系。重启后可由原后端回放历史。
- **支持图片输入。** `initialize` 声明 `promptCapabilities.image`，Zed 的图片附件原样转给后端。当前模型不接受图片时，由后端返回错误。
- **共用工作区 Skill。** 将 `.claude/skills/` 下可移植的 Skill 发布为斜杠命令，例如 `/review`。

## Zed 配置与 daemon 参数

在 Zed 的 `settings.json` 配置 `agent_servers`。`command` 填 `acp-router` 的绝对路径，`args` 默认填 `["connect"]`。如果使用 Zed SSH 工作区，填远端机器上的路径。

可以把 [`config/zed-settings.json`](config/zed-settings.json) 中的 `acp-router` 条目合并到现有 `agent_servers`。示例使用 Codex，要改用 Antigravity 时，将 `args` 中的 `codex` 改为 `antigravity`。如果仓库放在其他目录，修改 `command` 中的路径。

| 配置位置 | 可设置项 | 生效范围 |
| --- | --- | --- |
| Zed `settings.json` | `command`、`args`、`env` | Zed 启动的 `connect` 进程 |
| Zed `args` 或 `env` | `--socket` 或 `ACPCLI_SOCKET` | 指定连接地址，须与 daemon 的 socket 一致 |
| Zed `args` 或 `env` | `--state-dir` 或 `ACPCLI_STATE_DIR` | 未设置 socket 时，用于推导连接地址。daemon 的会话保存位置由它自己的配置决定 |
| Zed Agent Panel | 模型、推理强度、模式 | 当前会话，由所选后端提供可用选项 |
| Zed `args` | `connect --backend`、`connect --hide-tools` | 当前连接的新会话默认后端和工具卡过滤 |
| Zed `args` | `connect --review` 或 `connect --review=false` | 为当前连接启用或关闭 FUSE Review |
| daemon 启动参数 | `--state-dir`、`daemon --approval`、`daemon --history`、`daemon --prewarm` | 共享后端进程的审批策略、会话注册表、历史保存方式和启动时的预热 |
| daemon 运行环境 | `ACPCLI_*_COMMAND`、`CODEX_PATH` | 后端启动命令和 Codex 可执行文件路径 |

只需要修改连接地址时，可以直接在 Zed 写 `"args": ["--socket", "/absolute/path/daemon.sock", "connect"]`，也可以保留 `"args": ["connect"]`，在同一个 Agent 配置中写 `"env": {"ACPCLI_SOCKET": "/absolute/path/daemon.sock"}`。daemon 一侧使用相同的 socket 路径。已经运行的 daemon 独立读取自己的参数和环境，改完后台配置后需要重启 daemon。

例如，`"args": ["connect", "--backend", "codex", "--hide-tools", "read,search"]`。这些选项在 Zed 建立连接时生效。省略时沿用 daemon 的默认值，已有 daemon 启动命令也可以继续用。首次升级需要同时更新 `connect` 和 daemon 的二进制。

## 快速开始

需要 Go 1.26 或更新版本、Make、Zed，以及至少一个已安装并已登录的后端。下面以 Cursor 为例。

### 用脚本启动 daemon

在仓库根目录运行 `bash start.sh`。脚本会先执行 `make build`，若目标 socket 上已有旧的 daemon 进程会先停止并清理残留 socket，然后在后台长期启动新的 daemon（日志输出到 `logs/acpcli.log`，PID 记录在 `logs/daemon.pid`）。

审批、历史保存和预热的默认值集中在 `start.sh` 顶部。可直接编辑，也可用环境变量临时覆盖，例如 `ACPCLI_HISTORY=archive ACPCLI_PREWARM=codex bash start.sh`。

### 手动配置

1. 在仓库根目录构建。

   ```sh
   make build
   ```

2. 在终端确认 `agent acp --help` 可用，并按 Cursor 的流程完成登录。其他后端的启动命令见[后端配置](#后端配置)。

3. 启动 daemon。首次试用可关闭预热，只启动实际选择的后端。

   ```sh
   ./bin/acp-router daemon --approval ask --prewarm ""
   ```

   保持这个终端运行，在另一个终端执行 `tail -f logs/acpcli.log`。看到 `daemon listening` 后再连接。试用结束时，在 daemon 的终端按 Ctrl+C 即可停止服务。

4. 在 Zed 打开 **Agent Settings → External Agents → Add Agent → Add Custom Agent**，把 `command` 改为编译产物的绝对路径。 [Zed External Agents 文档](https://zed.dev/docs/ai/external-agents)

   ```json
   {
     "agent_servers": {
       "acp-router": {
         "type": "custom",
         "command": "/absolute/path/to/acp-router/bin/acp-router",
         "args": ["connect", "--backend", "cursor"]
       }
     }
   }
   ```

5. 在目标项目中打开 Agent Panel，创建 **acp-router** 线程。在 **Model** 菜单选择模型，再发送一条简单消息，例如「说明这个项目的入口文件」。确认回复能流式显示。下次打开同一个工作区时，可以从 Zed 的会话历史打开原线程继续对话，前提是原生会话或归档仍可用。

从直接启动路由器的旧配置迁移时，将 Zed 的 `command` 指向 `bin/acp-router`，在 `args` 中加入 `connect`，保留 `--backend` 等连接级选项，并将 `--approval` 和后端启动环境移至 daemon。原会话目录可继续使用。

## 架构

```mermaid
flowchart LR
    Zed["Zed Agent Panel"]
    Zed <-->|"ACP · stdio"| Bridge["acp-router connect"]
    Bridge <-->|"Unix socket"| Daemon["acp-router daemon"]
    Daemon --> Router["每个客户端连接的会话路由"]
    Router --> Store["会话 JSON"]
    Router -->|"普通会话"| Pool["每种后端一个共享池"]
    Router -->|"Review 会话"| Agent["每条后端会话的 Agent 进程"]
    Agent --> Overlay["FUSE overlay 工作区"]
    Workspace["真实工作区"] -->|"底层目录"| Overlay
    Overlay -->|"回合结束时收集文本改动"| Router
    Router -.->|"经原 ACP 连接调用 fs/write_text_file"| Zed
```

Zed 配置一个 Agent，`connect` 转发 ACP。daemon 为每个客户端连接创建会话路由，保存统一会话 ID、各后端原生会话绑定和轮次索引。普通会话共享后端进程，共享池会缓存已创建的普通会话返回的模型目录。Review 会话用独立进程在各自的挂载目录运行，以覆盖依赖进程工作目录的工具调用。

### FUSE Review

FUSE（Filesystem in Userspace，用户空间文件系统）用于让 Agent 在 overlay 中工作。Linux 上安装 `fuse-overlayfs` 和 `fusermount3`，确保 daemon 启动用户可以访问 `/dev/fuse`，然后启动：

```sh
./bin/acp-router daemon --approval ask --prewarm cursor,codex
```

在 Zed 中把 `args` 改为 `["connect", "--backend", "cursor", "--review"]`。Zed 通过 ACP 声明 `fs.writeTextFile`。后端成功完成一轮后，路由器提取本轮的普通 UTF-8 文本修改，通过当前连接向 Zed 发出 `fs/write_text_file`。Zed 在 **Review Changes** 中展示修改。切换后端时，每条后端会话使用自己的挂载，回写只读取执行本轮的挂载。关闭会话会清理挂载，重开历史会话会创建新挂载。

回写支持单个不超过 8 MiB 的普通 UTF-8 文本文件。涉及普通文本文件删除或重命名时，路由器将本轮文本改动一起导出为补丁，回合结果会给出补丁路径。可在真实工作区用 `git apply --stat <补丁路径>` 查看范围，用 `git apply --check <补丁路径>` 检查冲突，审核后用 `git apply <补丁路径>` 应用。补丁保存在 daemon 所在机器的临时目录，关闭会话后仍可使用。权限位、二进制和符号链接的改动不回写。FUSE overlay 隔离工作区内经挂载目录进行的写入，Agent 访问绝对路径、工作区外路径或运行命令仍受后端权限策略控制。

试用时先停止同一 socket 上运行的旧 daemon，再用上面的命令启动。重新连接 Zed，在新线程里让 Agent 新建或编辑一个小文本文件。等回合结束后，在 **Review Changes** 查看改动。如果启动失败，用 `ls -l /dev/fuse` 和 `command -v fuse-overlayfs fusermount3` 确认 daemon 所在机器的设备和工具可用。如果对话正常但面板没有改动，查看 Zed 的 ACP 日志，确认 `initialize` 声明了 `fs.writeTextFile`，并检查是否收到 `fs/write_text_file`。

## 隐藏工具卡

在 Zed 的 `args` 中设置 `["connect", "--hide-tools", "read,search,think"]`，也可以在该 Agent 的 `env` 中设置 `ACPCLI_HIDE_TOOLS`。命令行优先，默认显示全部。类别包括 `read`、`edit`、`delete`、`move`、`search`、`execute`、`think`、`fetch`、`switch_mode`、`other`。需要审批的隐藏工具会在弹出审批前显示。

## 后端配置

| 后端 | `--backend` | 默认启动命令 | 命令覆盖 |
| --- | --- | --- | --- |
| [Claude Code](https://github.com/agentclientprotocol/claude-agent-acp) | `claude` | `claude-agent-acp` | `ACPCLI_CLAUDE_COMMAND` |
| [Codex](https://pkg.go.dev/github.com/afrase/codex-acp-go) | `codex` | 内嵌 Go ACP 适配器启动 `codex app-server` | `ACPCLI_CODEX_COMMAND` |
| [Cursor](https://cursor.com/docs/cli/acp) | `cursor` | `agent acp` | `ACPCLI_CURSOR_COMMAND` |
| [Antigravity](https://antigravity.google/docs/cli/acp/) | `antigravity` | `agy acp` | `ACPCLI_ANTIGRAVITY_COMMAND` |
| [WorkBuddy Code](https://www.codebuddy.cn/docs/cli/acp) | `workbuddy` | `codebuddy --acp` | `ACPCLI_WORKBUDDY_COMMAND` |

省略 `--backend` 时默认使用 Claude Code。各后端沿用自己的凭据。请先按对应 CLI 或 ACP 适配器的文档完成登录。

审批层级由 ACP Router 统一选择，再按后端各自的方式生效。在启动 daemon 时传入 `--approval`，或给 daemon 设置 `ACPCLI_APPROVAL`。默认是 `full`（全部授权）。未显式设置时，仍兼容旧开关 `ACPCLI_SKIP_PERMISSIONS`（`false` 等同 `ask`，`true` 等同 `full`）。自动允许时选后端给出的第一个 allow 选项，后端没有 allow 选项的请求仍交给客户端。

| 层级 | 取值 | 行为 |
| --- | --- | --- |
| 询问 | `ask` | 工具调用仍交给客户端审批 |
| 自动编辑 | `edit` | 能自动改文件的后端切到对应模式；其余调用仍审批 |
| 全部授权 | `full` | 后端能跳过审批的加上自己的参数或模式，其余 `session/request_permission` 由 ACP Router 自动允许 |

一个值作用到全部后端，例如 `--approval full`。也可以按后端分开写：`--approval antigravity=full,cursor=ask,codex=edit`。`agy` 是 `antigravity` 的别名，`全部授权` 与 `full` 相同。

| 后端 | 自动编辑 | 全部授权 |
| --- | --- | --- |
| Antigravity | 会话模式 `accept-edits` | `agy acp --dangerously-skip-permissions`，并自动允许剩余审批 |
| Cursor | `agent acp --auto-review` | `agent acp --force --trust`，并自动允许剩余审批 |
| Claude Code | 会话模式 `acceptEdits` | 会话模式 `bypassPermissions`，并自动允许剩余审批 |
| Codex | 会话模式 `agent` | 会话模式 `agent-full-access`，并自动允许剩余审批 |

`ACPCLI_*_COMMAND` 已显式指定启动命令时，不再追加参数；层级里的会话模式和自动允许仍然生效。常驻服务要在 `acp-router daemon` 的启动参数里带上 `--approval`，只写在 `connect` 的参数里不会作用到后端进程。

Codex 默认使用内嵌的 Go ACP 适配器。运行机器需要已安装并登录的 `codex`，可通过 `CODEX_PATH` 指定可执行文件。使用 Zed SSH 工作区时，ACP Router 在远端启动 `codex app-server`。已有的 `ACPCLI_CODEX_COMMAND` 仍优先使用，可显式切回外部适配器。

命令覆盖的值是 JSON 数组，第一项为可执行文件，其余项为参数。把变量放在启动 daemon 的终端或服务环境里。例如，使用外部 Claude Code 适配器时可以这样启动。如果 daemon 的 `PATH` 找不到 `npx`，可在数组的第一项使用绝对路径。

```sh
ACPCLI_CLAUDE_COMMAND='["npx","-y","@agentclientprotocol/claude-agent-acp"]' \
  ./bin/acp-router daemon --approval ask --prewarm ""
```

ACP 模型 ID 使用 `<后端>/<原生模型 ID>`，例如 `codex/gpt-6.2-sol`。面板使用后端提供的显示名称，模型和推理档位依实际安装版本和账户而定。 [ACP 会话配置协议](https://agentclientprotocol.com/protocol/v1/session-config-options)

### 保留已启动的后端

daemon 在客户端连接存续期间保留已用的后端会话，切回时复用原生会话和配置。

## 常驻服务

在运行后端的机器上启动一个服务。例如，在 Zed SSH 工作区中，在远端主机执行：

```sh
./bin/acp-router daemon --approval full --prewarm codex,cursor,antigravity
```

### 参数速查

全局参数写在 `daemon`、`connect` 或 `session` 前。`--approval`、`--history` 和 `--prewarm` 写在 `daemon` 后，`--backend` 和 `--hide-tools` 写在 `connect` 后，`--review` 写在要配置的 `connect` 或 `daemon` 后。可运行 `./bin/acp-router --help`、`./bin/acp-router connect --help` 和 `./bin/acp-router daemon --help` 查看完整列表。

| 参数 | 默认值 | 用途 |
| --- | --- | --- |
| `--state-dir` | 系统用户配置目录下的 `acpcli/sessions` | 会话注册表目录，也可用 `ACPCLI_STATE_DIR` |
| `--socket` | 注册表目录同级的 `daemon.sock` | daemon 和 `connect` 要使用同一路径，也可用 `ACPCLI_SOCKET` |
| `connect --backend` | `claude` | 新线程默认后端 |
| `connect --hide-tools` | 空 | 按类别隐藏工具卡，也可用 `ACPCLI_HIDE_TOOLS` |
| `daemon --approval` | `full` | 后端工具审批策略，也可用 `ACPCLI_APPROVAL` |
| `daemon --history` | `reference` | 历史保存方式，也可用 `ACPCLI_HISTORY` |
| `daemon --prewarm` | `codex,cursor,antigravity,workbuddy` | 启动时探测的后端列表，传 `""` 跳过 |
| `daemon --review` | 关闭 | 启用 Linux FUSE Review |

### Socket 与 Zed SSH 工作区

让服务在你使用 Zed 期间持续运行。将 Zed 自定义 Agent 的 `command` 指向同一个绝对路径，`args` 设为 `["connect"]`。Zed 仍通过 stdio 使用 ACP，桥接进程将消息转发到 Unix socket。默认 socket 位于状态目录的上一级，文件名为 `daemon.sock`。如需指定其他路径，可在服务和桥接进程两端使用同一个 `--socket` 或 `ACPCLI_SOCKET`。

在 Zed SSH 工作区里，把二进制放到远端，并以远端工作区用户启动 daemon 和安装、登录后端。Zed 在远端运行 `connect`，所以 `command` 填远端的绝对路径。自定义 socket 时，例如用 `./bin/acp-router --socket /absolute/path/daemon.sock daemon --approval ask --prewarm ""` 启动，并把 Zed 的 `args` 设为 `["--socket", "/absolute/path/daemon.sock", "connect", "--backend", "codex"]`。

### 切换模型与后端

普通会话使用每种后端一个共享 ACP 运行实例。不同工作区在同一实例中创建独立会话，活动工具和 MCP 服务可产生各自的子进程。共享连接向后端声明 ACP 基础客户端能力，支持核心审批。

在 Zed 的 **Model** 菜单选择带后端标识的模型。推理强度和模式取决于目标后端提供的配置。同后端换模型会继续使用原生会话。跨后端切换会打开或恢复目标原生会话，在下一条提示附上近期尚未交接的对话文本。统一会话 ID 保持稳定，执行中或等待审批时需先结束或取消当前回合。

daemon 默认预热 Codex、Cursor 和 Antigravity。可用 `--prewarm` 指定名单或传入空值关闭预热。预热会启动短生命周期的后端进程，完成握手并创建一条临时空会话，随后退出。当前预热结果还未写入共享模型目录，所以日志里的 `backend prewarm ready` 只表示探测成功。如果首次使用时菜单里缺少目标后端的模型，可在 Zed 中配置 `connect --backend <后端>`，再开新线程直接使用该后端。日志出现 `daemon listening` 后即可连接。预热失败会写入日志，其他后端仍可用。

客户端断开会关闭其活动会话，daemon 和共享后端继续运行，已保存的聊天可重新加载。活动回合与待审批请求的断线重接属于后续工作。

## 会话管理

ACP Router 提供 `session/new`、`session/list`、`session/load` 和 `session/close`。也可以在终端以 JSON 查看会话注册表。

```sh
./bin/acp-router session list
./bin/acp-router --state-dir /path/to/sessions session list
```

注册表默认位于系统用户配置目录下的 `acpcli/sessions`，可通过 `--state-dir` 或 `ACPCLI_STATE_DIR` 指定。恢复时，客户端提供原始工作区和本次连接需要的 MCP 配置。

启动 daemon 时用 `daemon --history reference|archive` 或环境变量 `ACPCLI_HISTORY` 选择保存方式，例如 `./bin/acp-router daemon --history archive`。

- `reference`（默认）保存统一会话 ID、工作区和原生会话绑定。daemon 额外保存每轮归属和各后端的同步进度，恢复时按全局轮次拼接各后端的原生回放。后端需要保留原生会话并能完整回放用户提示。
- `archive` 在索引之外，还保存通过 ACP Router 发送的用户输入和收到的可回放事件，包括回复、工具调用和计划。已有完整归档时，原生会话暂时不可用也能回放。活动工具和审批请求仍由原后端持有。

切换模型时，ACP Router 优先复用已连接的后端，其次恢复登记的原生会话，首次使用才创建。切换成功后，下一条提示只附上目标后端尚未收到的最近对话，统一会话 ID 保持不变。daemon 在发给后端的提示里携带轮次标记，以便恢复时准确拼接并移除交接文本。旧会话仍可按最后保存的后端恢复，该版本之前的跨后端历史缺少全局轮次索引。

daemon 也提供显式的 `session/replace_backend` 扩展请求，接收 `sessionId` 和带后端前缀的 `modelId`。它为指定后端创建新的原生会话，旧历史索引仍指向原会话。

关闭会话连接后，注册记录仍可用于查找。历史回放要求原后端支持 `session/load`，并且仍保留对应会话。daemon 支持跨后端交接。 [ACP 会话恢复协议](https://agentclientprotocol.com/protocol/v1/session-setup)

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

## 常见问题

- **Zed 连不上 daemon。** 确认 `logs/acpcli.log` 中有 `daemon listening`，Zed 运行的是正确机器上的二进制，且两端使用同一个 socket 路径。配置了 `--state-dir` 时，默认 socket 会随注册表目录变化。
- **后端启动或切换失败。** 用启动 daemon 的同一个用户确认后端命令在 `PATH` 上，并检查登录状态和 `*_COMMAND` 覆盖。用 `tail -f logs/acpcli.log` 查看启动、切换和复用的结果。在 Zed 运行 `dev: open acp logs`，可对照 `session/set_config_option` 请求与响应。 [Zed ACP 调试文档](https://zed.dev/docs/ai/external-agents#debugging)
- **Codex 报 `thread_active_writer`。** 另一个 Codex 客户端已经持有报错中 `threadId` 对应会话的写权限。要继续原会话，先在仍持有它的 Codex App、CLI、IDE 扩展或 Zed 中关闭对应会话，再重试。想并行使用已有上下文，可以在 Codex CLI 用 `codex fork <threadId>` 建立独立会话。命令需要 Codex 的原生线程 ID，可直接使用报错里的 `threadId`。 [Codex CLI 文档](https://developers.openai.com/codex/cli/reference#codex-fork)
- **会话列表为空或旧会话无法恢复。** 用相同的 `--state-dir` 执行 `acp-router session list`，核对注册记录和原工作区。默认的 `reference` 方式依赖原生后端保留会话并支持 `session/load`。如果需要由 Router 保存可回放内容，可在后续对话前启用 `--history archive`。

## 待办

- [ ] **面向 Agent CLI 的轻量 FUSE 项目挂载。** 本机提供指定项目目录的文件服务，远端用 Go 的 `go-fuse` 把目录挂载给 Codex、Cursor 和 Antigravity，传输走 SSH。第一版覆盖目录查找与枚举、属性查询、读写、截断、创建、删除和重命名，并支持按项目配置排除构建产物和依赖目录。文件操作限制在导出的项目根目录内，暂未实现的文件语义显式返回错误。验收时用真实 CLI 验证搜索、读改代码、原子保存和断线报错。Shell、Git 和构建仍在 CLI 所在的远端执行。 [go-fuse](https://github.com/hanwen/go-fuse) · [Linux FUSE](https://docs.kernel.org/filesystems/fuse/fuse.html)
- [ ] **终端 Agent CLI。** 新增 `acp-router chat`，支持用 `acp-router --backend codex chat` 创建会话、用 `acp-router chat --resume <session-id>` 恢复会话。终端作为 ACP 客户端接入现有会话服务，负责输入、流式输出、审批交互和 Ctrl+C 取消。后端选择、模型配置、Skill 和会话注册表与 Zed 共用。第一版验收包括在终端运行 `/review`、处理审批及取消，并在原入口退出后用同一会话 ID 从终端或 Zed 续聊。同一活动会话的多客户端控制和后台常驻留待后续实现。
- [ ] **通过 SSH 使用远端 CLI。** 接受 `ssh user@host` 形式的连接配置，支持交互式密码认证和 SSH 密钥。连接后，发现该远端用户已安装的 ACP 适配器，首批支持 `codex-acp`。在服务器上的目标仓库启动适配器，沿用该用户的 Codex 登录、配置和权限。Zed 继续使用原有 Agent Panel，ACP Router 通过 SSH 的标准输入输出双向转发 ACP。文件操作和命令执行发生在远端仓库，服务器只需开放 SSH，无需另外开放 Codex 端口。 [codex-acp 文档](https://github.com/agentclientprotocol/codex-acp) · [Zed 远程开发](https://zed.dev/docs/remote-development)

## 开发与贡献

```sh
make test
make vet
make build
```

| 目录 | 职责 |
| --- | --- |
| [`cmd/acp-router/`](cmd/acp-router/) | CLI 参数、daemon 启动入口和本地会话列表 |
| [`internal/acp`](internal/acp) | JSON-RPC 消息、连接及在途请求 |
| [`internal/backend`](internal/backend) | 后端子进程、ACP 握手及原生会话创建和恢复 |
| [`internal/providers`](internal/providers) | 各 CLI 独立的启动定义、适配器注册及命令覆盖 |
| [`internal/session`](internal/session) | 会话路由、生命周期、状态持久化、回合取消及事件转发 |
| [`internal/skill`](internal/skill) | Skill 文件解析、命令目录及参数展开 |

新增 CLI 适配时，在 `internal/providers` 中定义入口并注册，然后验证会话创建、模型配置、流式回复和恢复。报告问题时，请附上操作系统、Go 版本、ACP 客户端、后端 CLI 或适配器版本、复现步骤和脱敏日志。

## 许可证

仓库尚未指定开源许可证。
