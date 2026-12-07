# ACP Router 架构与模块职责

[English](architecture.md) | [简体中文](architecture.zh-CN.md)

本文按目录说明 `acp-router` 的模块划分、职责边界、关键调用链和设计取舍，用于快速理解与审查源码。快速开始见 [README.zh-CN.md](../README.zh-CN.md)，参数与配置细节见[配置指南](configuration.zh-CN.md)。

## 1. 项目定位与进程形态

`acp-router` 是一个用 Go 编写的 ACP（Agent Client Protocol）路由器：

- 对 ACP 客户端（如 Zed）暴露一个统一 External Agent。
- 对内管理并复用多种后端（Claude Code、Codex、Cursor、Antigravity、WorkBuddy Code）。
- 维护统一会话 ID 与各后端原生会话 ID 的绑定及跨后端上下文交接。
- 可选使用 Linux FUSE overlay 隔离单轮文件改动，并在回合结束后回写给客户端审核。

进程形态分两层：

```text
Zed（ACP 客户端）
  └─ acp-router connect      每个连接一个，负责 stdio ↔ Unix socket 透传
       └─ acp-router daemon  常驻服务，持有共享池、会话路由与 FUSE 工作区
            ├─ pool           普通会话：每种后端一个共享进程
            └─ backend.Process Review 会话：每条活动后端会话独立进程
```

## 2. 目录总览

```text
.
├── cmd/acp-router/          CLI 入口、daemon/connect/session 子命令、日志
├── internal/
│   ├── acp/                 ACP JSON-RPC 类型与 Peer
│   ├── backend/             后端进程启动、传输、原生会话
│   ├── providers/           后端注册表与审批策略
│   │   ├── claude/          Claude Code 适配器定义
│   │   ├── codex/           Codex 适配器定义（内嵌 Go ACP）
│   │   ├── cursor/          Cursor 适配器定义
│   │   ├── antigravity/     Antigravity 适配器定义
│   │   └── workbuddy/       WorkBuddy Code 适配器定义
│   ├── daemon/              Unix socket 服务、连接装配、预热
│   ├── pool/                跨客户端共享后端进程与会话归属路由
│   ├── session/             每连接的会话路由、会话状态机、历史与配置
│   ├── review/              FUSE overlay 工作区、路径转换、改动回写
│   └── skill/               SKILL.md 发现、命令发布、参数展开
├── docs/                    中英文架构、配置与 FUSE Review 文档
├── config/                  示例 Zed Agent 配置
├── Makefile                 构建、测试（-race）、静态检查
└── start.sh                 构建并重启后台 daemon 的辅助脚本
```

## 3. 模块职责

### 3.1 `cmd/acp-router/` — 命令行入口

解析参数、选择运行模式、准备日志和状态目录；业务逻辑全部下沉到 `internal/`。

| 文件 | 职责 |
| --- | --- |
| `main.go` | 定义全局 flag（`--socket`、`--state-dir`）与 `daemon` / `connect` / `session list` 子命令；`compatibleArgs` 兼容旧版单横线写法；`openStore` 默认目录为 `~/.config/acpcli/sessions`。 |
| `daemon.go` | `socketPath` 在未指定 `--socket` 时从 `--state-dir` 推导 `daemon.sock`；`serveDaemon` 装配 daemon 配置并调用 `daemon.ServeBackends`；`connectClient` 收集连接级覆盖项并调用 `daemon.Connect`。 |
| `logging.go` | 从可执行文件位置反推仓库根目录的 `logs/acpcli.log`，日志带 PID 前缀。 |

### 3.2 `internal/acp/` — ACP 协议与 Peer

纯协议层，不感知会话、后端或文件路径。

| 文件 | 职责 |
| --- | --- |
| `message.go` | `Object` / `Raw` / `Decode` 泛型辅助、`Message` / `Error` / `ReplyMessage`、`AutoApproveResult`（选择第一个 `allow*` 选项）。 |
| `peer.go` | 基于换行分隔 JSON 的对等端：请求 ID 自增、等待表、`Call` / `Start` 超时控制，以及 `SendOrdered`（在写锁内先释放会话操作锁再写出回复和缓冲更新，保证对客户端原子可见）。 |

### 3.3 `internal/backend/` — 后端进程与原生会话

把 `backend.Definition` 变成可用的 `acp.Peer`，并完成 ACP v1 握手与原生会话创建/加载。

| 文件 | 职责 |
| --- | --- |
| `process.go` | `Definition`（`ID`、`Name`、`Command` 或 `Run`、`Approvals`）；`Start` 在 `Command` 非空时启动子进程，否则用 `net.Pipe` 启动进程内 Go 适配器（Codex）；`Serve` 读取直到 EOF 并回收。 |
| `session.go` | `OpenSession` 在 30 秒超时内完成 `initialize`（协议版本 1）与 `session/new` / `session/load`，并在返回前触发 `beforeReplay` 开启回放收集。 |

### 3.4 `internal/providers/` — 后端注册与审批策略

集中管理支持的后端、启动命令覆盖（`ACPCLI_<ID>_COMMAND`）以及 `ask` / `edit` / `full` 审批级别在各后端的落地方式。

| 包 / 文件 | 职责 |
| --- | --- |
| `registry.go` | 固定注册 `claude`、`codex`、`cursor`、`antigravity`、`workbuddy`；读取 `ACPCLI_*_COMMAND`（JSON 数组）并应用审批策略。 |
| `approval.go` | 解析优先级：`--approval` > `ACPCLI_APPROVAL` > 旧开关 `ACPCLI_SKIP_PERMISSIONS` > `full`；支持全局级别或 `id=level` 列表（`agy` 为 `antigravity` 别名）。 |
| `claude/` | `claude-agent-acp`；`edit` → `acceptEdits` 模式，`full` → `bypassPermissions` 模式 + 自动允许。 |
| `codex/` | 内嵌 `codex-acp-go`（支持 `CODEX_PATH`），在进程内拉起 `codex app-server`；`edit` → `agent`，`full` → `agent-full-access` + 自动允许。 |
| `cursor/` | `agent acp`；`edit` → `--auto-review`，`full` → `--force --trust` + 自动允许。 |
| `antigravity/` | `agy acp`；`edit` → `accept-edits` 模式，`full` → `--dangerously-skip-permissions` + 自动允许。 |
| `workbuddy/` | `codebuddy --acp`；`edit` → `--permission-mode acceptEdits`，`full` → 自动允许。 |

### 3.5 `internal/daemon/` — 常驻服务与连接装配

| 文件 | 职责 |
| --- | --- |
| `service.go` | `ServeBackends` 在 Review 开启时校验 FUSE 环境，为每种后端创建 `pool.Pool` 并挂上 `ModelCatalog`，在接收连接前并发预热 `prewarmBackends`，为每个客户端调用 `session.Serve`（普通连接用池化定义，Review 连接用未池化定义）。 |
| `socket.go` | `Serve` 创建 `0700` 目录和 `0600` Unix socket；`readClientOptions` 解析可选的 NUL 开头 JSON 覆盖头（`backend`、`hideTools`、`review`）；`Connect` / `Dial` 将 stdio 双向转发到 socket。 |

### 3.6 `internal/pool/` — 共享后端进程池

让多个 ACP 客户端共享同一种后端进程，同时按 `nativeSessionId` 隔离会话与消息。

| 文件 | 职责 |
| --- | --- |
| `pool.go` | 懒启动共享进程（用最小 `{}` 能力做一次 `initialize`），退出后自动重建；通过 `net.Pipe` 暴露合成的 `Definition()`；`Catalog()` 缓存最近一次 `configOptions`。 |
| `shared.go` | 维护 `owners[nativeSessionId] -> *attachment`；`dispatch` 按 `sessionId` 路由通知和回调；`open` 用 `openSlot` 串行化 `session/new` / `session/load` 并缓冲启动元数据；每个客户端有 128 容量的更新队列，慢客户端会被断开而不是堵住共享读循环；断线时 `release` 取消并关闭名下原生会话。 |
| `prewarm.go` | `Prewarm` / `DiscoverCatalog` 在临时目录开一次短命会话，既预热运行环境也填充模型目录。 |

### 3.7 `internal/session/` — 会话路由与状态机

`acp-router` 的编排核心，17 个文件的详细索引见 [internal/session/doc.go](../internal/session/doc.go)：

- **连接与请求分发**：`serve.go`、`router.go`、`requests.go`、`pending.go`
- **会话生命周期与持久化**：`lifecycle.go`、`session_store.go`
- **后端选择与模型/配置映射**：`backend_session.go`、`backend_selection.go`、`config.go`、`models.go`
- **回合、事件转发、历史、交接、Skill 与工具过滤**：`turn.go`、`events.go`、`review_stream.go`、`history.go`、`handoff.go`、`skills.go`、`toolfilter.go`

### 3.8 `internal/review/` — FUSE 隔离工作区与改动回写

用户侧原理与限制见 [FUSE Review 指南](fuse-review.zh-CN.md)。

| 文件 | 职责 |
| --- | --- |
| `fuse.go` | 基于 `go-fuse/v2` 实现内嵌写时复制 FUSE 文件系统：未修改的 lower 读取零缓存直通 `source`，所有写入与 whiteout 隔离在 `upper`。 |
| `workspace.go` | 校验 Linux / `fusermount3` / `/dev/fuse`；`Open` / `OpenKeyed` 管理挂载与清理；拒绝符号链接和特殊文件；限制单文件 8 MiB；排除 `.git`、`node_modules`、`.venv`。 |
| `protocol.go` | `ToBackend` / `ToClient` 递归改写任意嵌套 JSON 中的路径（含 `file://` URI 和嵌入路径）；`RewriteText` 处理跨 chunk 流式路径；`FileRequest` 处理 `fs/read_text_file` / `fs/write_text_file`。 |
| `turn.go` | `Begin` 清理 `upper` 中待刷新条目并记录 `real`/`upper`/脏文件基线；`Finish` 对比 `upper`，非重叠文本冲突先三方合并，普通 UTF-8 文本编辑通过 `fs/write_text_file` 回写客户端，删除直接移除真实文件，重叠冲突时导出补丁。 |
| `patch.go` | 在系统临时目录生成统一 diff 补丁供人工 `git apply`。 |
| `git.go` | `Begin` 时清理残留 `upper/.git` 覆盖以直通真实 `.git`；`Finish` 时仅对 overlay 中 `.git` 实际发生变动的仓库同步回写。 |
| `device_unix.go` / `device_other.go` | 平台相关的设备判断、目录权限与 `flock` 封装。 |

### 3.9 `internal/skill/` — 工作区 Skill

| 文件 | 职责 |
| --- | --- |
| `load.go` | 扫描 `<cwd>/.claude/skills/<name>/SKILL.md`（匹配 `^[a-z0-9]+(-[a-z0-9]+)*$`）；解析 YAML frontmatter；跳过含 Claude 专有语义的 Skill（`context`、`hooks`、`allowed-tools`、`model`、`agent`、正文含 `` !` ``）。 |
| `catalog.go` | `Catalog.Commands()` 输出命令名、描述和参数提示。 |
| `expand.go` | 展开 `/name args`，替换 `$ARGUMENTS`、`$ARGUMENTS[N]`、`$N` 和 `${CLAUDE_SKILL_DIR}`。 |

## 4. 关键调用链

### 建立连接

```text
Zed → cmd/acp-router connect
     → daemon.Connect（可选 NUL 开头 ClientOptions）
     → Unix socket
     → daemon.Serve accept
     → session.Serve（每连接一个 router）
```

### 一条提示词回合

```text
session/prompt
  → 校验后端、反前缀模型 ID、展开 Skill
  → 记录轮次、注入 [acpcli session <id> turn <n>] 标记（+ 交接文本）、保存绑定
  → （Review）Begin 快照并把路径改写为挂载路径
  → 后端 session/prompt
  → 后端通知经 events.go 改写、过滤、归档、转发
  → （Review）Finish 对比 + fs/write_text_file 回写（+ syncGit）
  → 标记轮次完成，更新 handoff 状态
```

### 切换模型 / 后端

```text
session/set_config_option(acpcli/model = backend/model)
  → 打开或复用目标后端会话
  → 在目标后端应用原生模型 ID
  → 保存绑定、激活连接、返回统一配置快照
```

## 5. 依赖方向

```text
cmd/acp-router
  └── daemon
        ├── providers ──> backend
        ├── pool ──────> backend ──> acp
        ├── review ────> acp
        └── session
              ├── acp
              ├── backend
              ├── pool（通过 daemon 注入的 Definition）
              ├── review
              └── skill
```

约束：
- `acp` 不依赖其他内部业务包。
- `skill` 只依赖标准库和 `yaml.v3`。
- `review` 只依赖 `acp` 和操作系统能力。
- `providers` 只构造 `backend.Definition`，不直接拉起进程。

## 6. 维护提示

1. **普通共享池与 Review 隔离的边界**：普通会话共享进程以降低冷启动开销；Review 必须 1 对 1 独立进程，因为工具与子进程依赖操作系统进程 `cwd`。修改连接装配逻辑时不可破坏这一区分。
2. **历史轮次标记**：跨后端恢复依赖提示词里的 `[acpcli session <id> turn <n>]` 标记，修改提示词构造或回放逻辑时须同步维护 `markPrompt` 与 `indexReplay`。
3. **Skill 扫描范围与文本块限制**：当前只扫描 `<cwd>/.claude/skills`（未扫 `~/.agents/skills`），且 `expandSkill` 只检查第一个文本块。
4. **测试约定**：使用 `make test` 运行竞态检测；真实 FUSE 挂载用例需要 Linux、可用 `/dev/fuse` 和 `fusermount3`。
