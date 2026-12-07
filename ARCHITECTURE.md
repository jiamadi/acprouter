# ACP Router 目录与模块职责

本文按目录说明 `acp-router` 的模块划分、职责边界、关键入口和调用关系，用于快速定位代码。用户使用说明见 [README.md](README.md)，开发约定见 [AGENTS.md](AGENTS.md)。

## 1. 项目定位

`acp-router` 是一个用 Go 编写的 ACP（Agent Client Protocol）路由器：

- 对 ACP 客户端（Zed）暴露一个 Agent。
- 对内启动并复用多种后端（Claude Code、Codex、Cursor、Antigravity、WorkBuddy Code）。
- 维护统一会话 ID 与各后端原生会话 ID 的绑定。
- Review 用 Linux FUSE 或 macOS APFS 克隆隔离会话文件改动，再把文本回写给客户端审核。

进程形态分两层：

```
Zed（ACP 客户端）
  └─ acp-router connect      每连接一个，stdio ↔ Unix socket 桥接
       └─ acp-router daemon  常驻，持有共享后端、会话路由和 Review 工作区
            ├─ pool           普通会话：每种后端一个共享进程
            └─ backend.Process Review 会话：每条后端会话独立进程
```

## 2. 目录总览

```
.
├── cmd/acp-router/          CLI 入口、daemon/connect 子命令、日志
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
│   ├── review/              Review 工作区、路径转换、改动回写
│   └── skill/               SKILL.md 发现、命令发布、参数展开
├── config/                  示例 Zed Agent 配置
├── bin/                     构建产物（git 忽略）
├── logs/                    运行日志（git 忽略）
├── .zed/                    本仓库的 Zed 本地设置（gopls）
├── Makefile                 构建、测试、静态检查
├── start.sh                 daemon 启动脚本
├── README.md                用户文档
└── AGENTS.md                开发约定
```

## 3. 模块职责

### 3.1 `cmd/acp-router/` — 命令行入口

**职责**：解析参数、选择运行模式、准备日志和状态目录。业务逻辑尽量下沉到 `internal`。

| 文件 | 职责 |
| --- | --- |
| `main.go` | 定义全局 flag 与 `daemon` / `connect` / `session list` 子命令；`compatibleArgs` 兼容历史单横线写法；`openStore` 决定默认会话目录 `~/.config/acpcli/sessions` |
| `daemon.go` | `socketPath` 推导 socket 位置；`serveDaemon` 汇总审批、历史模式并调用 `daemon.ServeBackends`；`connectClient` 生成本连接的覆盖项并调用 `daemon.Connect` |
| `logging.go` | 把日志写到二进制所在项目根目录的 `logs/acpcli.log`，前缀带 PID |

**主要 flag**：`--socket`、`--state-dir`。

**daemon 专属**：`--approval`（默认 `full`）、`--history`（`reference` / `archive`）、`--prewarm`、`--review`；**connect 专属**：`--backend`（默认 `claude`）、`--hide-tools`、`--review`（覆盖 daemon 设置）。

### 3.2 `internal/acp/` — ACP 协议与 Peer

**职责**：只做协议层，不理解会话和业务。

| 文件 | 职责 |
| --- | --- |
| `message.go` | `Object` / `Raw` / `Decode` 泛型辅助；`Message`、`Error`、`ReplyMessage`；`AutoApproveResult` 从权限选项里挑第一个 `allow*` |
| `peer.go` | 基于换行分隔 JSON 的 ACP 端点；请求 ID 自增、等待表、`Call` / `Start` 带 context 超时；`SendOrdered` 在写锁内先执行释放回调，保证“解锁会话”和“发出回复”原子有序 |

**边界**：不启动进程、不读写文件、不感知后端差异。

### 3.3 `internal/backend/` — 后端进程与原生会话

**职责**：把 `backend.Definition` 变成一个可用的 ACP Peer，并完成 ACP 初始化与会话创建/恢复。

| 文件 | 职责 |
| --- | --- |
| `process.go` | `Definition`（ID、Name、Command 或 Run、Approval 表）；`Process` 持有一个 ACP Peer 和生命周期；`Start` 优先启动外部命令（设置 cwd、继承 stderr），没有 Command 时用 `net.Pipe` 启动进程内适配器（Codex）；`Serve` 读取直到 EOF 并回收 |
| `session.go` | `OpenSession`：30 秒超时内完成 `initialize`，校验协议版本 1；按 `resumeID` 选择 `session/new` 或 `session/load`（要求后端声明 `loadSession`）；`beforeReplay` 用于在恢复时提前打开回放收集 |

**审批语义**：`Approval{Level, Args, Mode, Auto}`。`Args` 拼到启动命令，`Mode` 通过 `session/set_config_option` 下发，`Auto` 让路由器直接代答权限请求。

### 3.4 `internal/providers/` — 后端注册与审批策略

**职责**：把“支持哪些后端、各自怎么启动、审批怎么生效”集中在一个地方。

| 文件 | 职责 |
| --- | --- |
| `registry.go` | `Configured` 固定注册五个后端；读取 `ACPCLI_<ID>_COMMAND`（JSON 数组）覆盖启动命令；交给 `applyApproval` |
| `approval.go` | `ApprovalSpec` 处理优先级：显式 `--approval` > `ACPCLI_APPROVAL` > 旧开关 `ACPCLI_SKIP_PERMISSIONS` > 默认 `full`；`parseApproval` 支持整体级别或 `id=level` 列表（`agy` 是 `antigravity` 别名）；`applyApproval` 把参数或模式落到每个后端；`LogApprovals` 记录结果 |
| `claude/` | `claude-agent-acp`；`edit` → `acceptEdits`，`full` → `bypassPermissions` + 自动允许 |
| `codex/` | 内嵌 `codex-acp-go`，通过 `CODEX_PATH` 定位 `codex`，在本进程内跑 `codex app-server` |
| `cursor/` | `agent acp`；`edit` → `--auto-review`，`full` → `--force --trust` + 自动允许 |
| `antigravity/` | `agy acp`；`edit` → `accept-edits` 模式，`full` → `--dangerously-skip-permissions` + 自动允许 |
| `workbuddy/` | `codebuddy --acp`；`edit` → `--permission-mode acceptEdits` |

**扩展点**：新增后端通常只需新增一个子包并在 `registry.go` 的列表中加入；若后端有特殊审批方式，在 `Definition.Approvals` 中声明。

### 3.5 `internal/daemon/` — 常驻服务与连接装配

**职责**：监听 Unix socket，为每个客户端连接创建会话路由器，并管理共享后端池。

| 文件 | 职责 |
| --- | --- |
| `service.go` | `ServeBackends`：Review 模式下先检查平台环境；解析后端定义；为每种后端创建一个 `pool.Pool`；用池包装后的定义替换原始定义；开启 `KeepBackendsWarm` 并把 `ModelCatalog` 指向池缓存的模型目录；启动 `Serve`；`prewarmBackends` 并行预热，35 秒超时 |
| `socket.go` | `Serve`：创建 0700 目录和 0600 socket，accept 后每连接一个 goroutine，支持 `prepare` 启动前钩子；`readClientOptions` 支持以 NUL 开头的一行 JSON 作为连接级覆盖（backend / hideTools / review）；`Connect` 把 stdio 与 socket 双向拷贝；`Dial` 连接私有 socket |

**关键选择**：普通会话使用共享池；Review 会话使用未池化的定义，因为工具的进程 cwd 必须落在该会话自己的工作区里。

### 3.6 `internal/pool/` — 共享后端池

**职责**：让多个 ACP 客户端共享同一种后端进程，同时按原生 sessionId 隔离会话与消息。

| 文件 | 职责 |
| --- | --- |
| `pool.go` | `Pool` 懒启动共享进程；用最小 `clientCapabilities` 做一次 `initialize`（共享连接不能声明只有部分客户端支持的能力）；进程退出后自动重建；`serve` 对每个池客户端暴露一个合成 ACP Peer；`Catalog` 缓存最近一次 `session/new` 返回的 `configOptions` |
| `shared.go` | `shared` 维护 `owners: nativeSessionId → attachment`；`dispatch` 把后端通知按 sessionId 路由给所属客户端，后端回调转给对应客户端；`open` 串行化 `session/new` / `session/load`，在会话 ID 尚未确定时缓冲启动阶段的 `available_commands_update` / `config_option_update` / `current_mode_update`；`request` 拒绝非本客户端会话的请求；每个 attachment 有 128 容量的更新队列，慢客户端会被断开而不是阻塞共享读循环；`release` 在客户端断开时取消并关闭其原生会话 |
| `prewarm.go` | `Prewarm` 在临时 cwd 中启动一次 `session/new`，既预热运行环境也拿到模型目录；`DiscoverCatalog` 是底层实现 |

**边界**：池不理解统一会话 ID，只处理后端原生会话 ID；统一 ID 的映射在 `session` 包。

### 3.7 `internal/session/` — 会话路由与状态机

这是项目最大的包，按职责可分成以下几组文件。

#### 连接与请求分发

| 文件 | 职责 |
| --- | --- |
| `serve.go` | `router` 持有前端 Peer、后端定义、默认后端、活跃会话表；`Serve` 建立连接级生命周期，退出时等待 worker、关闭后端、释放会话记录 |
| `router.go` | `handle` 实现 ACP 方法分发：`initialize`（协议版本、能力声明）、`session/list`、`session/load`、`session/new`、`session/cancel`，其余方法要求会话存在并串行化；忙碌时允许配置类请求延迟处理；请求完成后统一走 `reply` |

#### 会话生命周期

| 文件 | 职责 |
| --- | --- |
| `lifecycle.go` | 生成 32 位十六进制会话 ID；加会话文件锁；`newSession` 加载工作区 Skill、连接默认后端（daemon 模式下失败会尝试其他有模型目录的后端）；`listSessions` 按 cwd 或 inode 过滤；`loadSession` 校验归属、工作区、后端，恢复 handoff 状态，失败时可回退到本地归档回放 |
| `session_store.go` | 会话记录 `sessionId/cwd/backend/nativeSessionId/handoff` 的 JSON 读写；临时文件 + fsync + rename 原子保存；每会话 `flock` 防止两个前端同时修改 |

#### 后端选择与配置

| 文件 | 职责 |
| --- | --- |
| `backend_session.go` | `connection` 表示一条后端连接及其状态（配置快照、命令列表、回放、工具过滤、Review 工作区）；`openBackend` 负责打开 Review 工作区与改写参数、启动后端、接管后端消息、初始化/恢复会话、下发审批模式 |
| `backend_selection.go` | `selectBackend` 复用 warm 连接或新建；`activateBackend` 把旧连接标记为 parked 或关闭；`saveBinding` 持久化原生会话绑定；`closeBackends` / `waitBackends` |
| `requests.go` | 方法级语义入口：`session/close`、`session/replace_backend`、统一模型切换、后端切换、普通配置透传、`session/prompt`（先展开 Skill 再进入 `turn.go`） |
| `models.go` | 统一模型目录 `acpcli/model`：把各后端模型聚合成 `backend/model` 形式的选项；`setUnifiedModel` 负责切换/替换时打开或复用目标后端会话 |
| `config.go` | 构造客户端可见的配置项；给模型 ID 加/去 `backend/` 前缀；缓存后端原始配置；非 daemon 模式提供 `acpcli/backend` 选择器 |
| `pending.go` | 回合进行中到达的配置/模型/模式变更先入队并乐观返回；回合结束后 `finishPending` 按 key 合并后顺序应用，并发布 `config_option_update` |

#### 回合、事件与历史

| 文件 | 职责 |
| --- | --- |
| `turn.go` | `promptTurn` 跟踪“请求已接受 → 后端已派发”的取消窗口；`prompt` 负责 Review 回合准备、历史轮次记录、提示词标记、绑定保存、后端调用、Review 回写、取消状态落库 |
| `events.go` | `fromBackend`：处理后端回调（权限请求、Review 文件读写、终端禁用、自动审批），改写 sessionId 和路径，合并 `available_commands_update`，写归档，过滤工具卡，最后发给客户端 |
| `history.go` | 轮次编号；在提示词前插入 `[acpcli session <id> turn <n>]` 标记，用它在后端回放中切分轮次；归档回放；跨后端恢复历史；标题提取 |
| `handoff.go` | 切换后端时把最近对话压缩成引用上下文（最多 32 轮、24 KiB，单轮 4 KiB）；原生会话绑定与“已读轮次”记录 |
| `review_stream.go` | 流式文本中的挂载路径改写缓存：处理跨 chunk 的路径前缀、`file://` lookbehind、空闲超时 flush |
| `toolfilter.go` | 按工具 kind 隐藏 `tool_call` 及其后续 `tool_call_update`；需要审批时把初始卡片临时“揭示”给客户端 |

#### Skill 与会话内辅助

| 文件 | 职责 |
| --- | --- |
| `skills.go` | 合并本地 Skill 命令与后端 `availableCommands`（给 ACP 客户端展示时去掉 `$` 前缀）；`expandSkill` 只处理第一个文本块；`nativeSkillPrompt` 把 `/name` 改写为 Codex 风格的 `$name` |

### 3.8 `internal/review/` — Review 隔离工作区与改动回写

**职责**：让 Agent 在 overlay 里读写，回合结束后只把普通文本改动回写给客户端或真实工作区。

| 文件 | 职责 |
| --- | --- |
| `fuse.go` | 基于 `go-fuse/v2` 实现内嵌写时复制（COW）FUSE 文件系统：未修改路径零缓存（`EntryTimeout`/`AttrTimeout`/`NegativeTimeout` 均为 `0`，不开 `FOPEN_KEEP_CACHE`）直通真实目录，写入与 `.wh.<name>` / `.wh..wh.opq` 删除标记隔离在 `upper` |
| `workspace.go` / `workspace_keyed.go` | 共用路径检查和工作区生命周期，确定性目录加锁，以及按文件类型和大小限制 ACP 文件读写 |
| `workspace_linux.go` | 检查 `/dev/fuse` 和 `fusermount3`，挂载和清理 Linux COW 视图 |
| `workspace_darwin.go` / `events_darwin.go` / `clone.go` | 在同卷建立 APFS 克隆，通过 FSEvents 与元数据快照在回合间刷新未修改路径，保留 Agent 草稿 |
| `protocol.go` | `ToBackend` / `ToClient` 递归改写所有嵌套字符串中的路径（含 `file://` URI、嵌入路径），避免 Mount/Real 路径泄漏；`RewriteText` 处理流式文本的跨块路径；`FileRequest` 实现后端发起的 `fs/read_text_file` / `fs/write_text_file`，限制在挂载内并校验 UTF-8 |
| `turn.go` | `Begin` 清理已完成回写的 `refresh` 条目并快照真实目录、upper 目录和 `.git`；`Finish` 对比 upper，非重叠文本冲突先通过 `git merge-file` 三方合并，普通写入通过 `fs/write_text_file` 回写，未并发修改的删除直接移除真实文件，重叠冲突导出补丁交由人工处理 |
| `index.go` | 读取 `.git/index` 与 HEAD 提交、列举脏路径，以及调用 `git merge-file` 进行三方文本自动合并 |
| `patch.go` | 生成统一 diff 补丁（新增、删除、修改、冲突场景）；补丁写入系统临时目录并保留 |
| `git.go` | `Begin` 时清理残留 `upper/.git` 覆盖以直通真实 `.git`；回合结束后仅对 overlay 中 `.git` 实际发生变动的仓库同步回真实仓库，带基线校验、白化/opaque 删除处理和符号链接防护 |
| `device_unix.go` / `device_other.go` | 平台差异：同设备判断、用户目录权限、`flock`；非 Unix 平台直接返回不支持 |

**回写流程**：

```
Agent 在 Linux FUSE 或 macOS APFS 工作区中读写
  → Finish 对比 upper 与基线
  → 普通 UTF-8 文本（含非重叠并发三方合并）：fs/write_text_file 发给客户端（Zed 显示 Review Changes）
  → 已删除路径（未并发修改）：直接从真实工作区删除；存在重叠文本冲突：导出 .patch 提示人工 git apply
  → .git 发生变更的仓库：syncGit 按基线校验后同步回真实仓库
```

### 3.9 `internal/skill/` — 工作区 Skill

**职责**：发现并解析工作区 Skill，把它们发布成 ACP 斜杠命令，并在调用时展开成提示词。

| 文件 | 职责 |
| --- | --- |
| `load.go` | 扫描 `<cwd>/.claude/skills/<name>/SKILL.md`；名称必须匹配 `^[a-z0-9]+(-[a-z0-9]+)*$`；解析 YAML frontmatter 的 `description`、`argument-hint`、`user-invocable`；跳过依赖 Claude 专有语义的 Skill（`context`、`hooks`、`allowed-tools`、`model`、`agent`、正文含 `` !` ``） |
| `catalog.go` | `Catalog.Commands` 输出命令名、描述和参数提示 |
| `expand.go` | 只接受以 `/` 开头的文本；按空白切出命令名和参数；替换 `$ARGUMENTS`、`$ARGUMENTS[N]`、`$N`、`${CLAUDE_SKILL_DIR}`；把 Skill 正文包装成“Apply the workspace skill …”提示 |

**当前边界**：只扫描工作区 `.claude/skills`，不扫描 WorkBuddy 的共享目录 `~/.agents/skills`。README 的待办中已记录这一点。

## 4. 关键调用链

### 4.1 建立连接

```
Zed → cmd/acp-router connect
     → daemon.Connect（可选 NUL 开头的 ClientOptions）
     → Unix socket
     → daemon.Serve accept
     → session.Serve（每个连接一个 router）
```

### 4.2 新建会话

```
session/new
  → 生成统一 sessionId，flock 会话记录
  → skill.Load(cwd)
  → 选择默认后端（daemon 模式失败时尝试其他后端）
  → pool：initialize + session/new
  → 保存 nativeSessionId 绑定
  → 返回统一 sessionId + 配置项 + available_commands_update
```

### 4.3 一条提示词

```
session/prompt
  → 校验后端、改写模型 ID、展开 Skill
  → 记录轮次、写入历史标记、保存绑定
  → （Review）Begin 快照并改写路径
  → 后端 session/prompt
  → 后端通知经 events.go 改写、过滤、转发
  → （Review）Finish + fs/write_text_file 回写
  → 标记轮次完成，更新 handoff 文本
```

### 4.4 切换模型 / 后端

```
session/set_config_option(acpcli/model = backend/model)
  → 打开或复用目标后端会话
  → 在目标后端设置原生模型 ID
  → 保存绑定、激活连接、返回统一配置快照
```

## 5. 依赖方向

```
cmd/acp-router
  └── daemon
        ├── providers ──> backend
        ├── pool ──────> backend ──> acp
        ├── review ────> acp
        └── session
              ├── acp
              ├── backend
              ├── pool（通过 daemon 注入的定义）
              ├── review
              └── skill
```

约束：

- `acp` 是最底层，不依赖其他业务包。
- `skill` 只依赖标准库和 YAML。
- `review` 只依赖 `acp` 和操作系统。
- `session` 是编排层，依赖面最广。
- `providers` 只产出 `backend.Definition`，不启动进程。

## 6. 非 Go 目录与文件

| 路径 | 职责 |
| --- | --- |
| `bin/` | `make build` 输出 `bin/acp-router`；已被 `.gitignore` 忽略。当前目录下的 `recovered-*.go.txt` 是本地恢复文本，不参与编译 |
| `logs/` | daemon 运行日志 `acpcli.log`、PID、启动日志；已被忽略 |
| `config/zed-settings.json` | 可合并到 Zed `settings.json` 的示例 Agent 配置（Codex + Review） |
| `.zed/settings.json` | 本仓库的 Zed 本地设置，目前只配置 gopls |
| `Makefile` | `build` / `test`（`-race`）/ `vet` / `clean` |
| `start.sh` | 构建、停止旧 daemon（按 pid 和 socket 查进程）、后台启动 daemon、等待 socket 就绪；审批/历史/预热默认值在文件顶部 |
| `README.md` | 安装、Zed 配置、FUSE Review、后端与审批说明 |
| `AGENTS.md` | 目录约定、测试约定（每包一个 `*_test.go`、外部测试包、`make test`） |

## 7. 观察与维护提示

1. **`session` 包偏大**：连接路由、会话生命周期、配置协商、历史、Skill、Review 流式改写都在一个包里。文件已按职责拆分，但包级耦合仍然较高；后续若要拆分，优先考虑把“历史/交接”和“配置/模型”独立成子包。
2. **Skill 发现范围有限**：目前只读 `<cwd>/.claude/skills`；`~/.agents/skills`（WorkBuddy 共享 Skill）没有接入，README 待办已记录。
3. **Skill 语法有三套形式**：ACP 的 `/name`、Codex 的 `$name`、以及混写的 `/$name`；当前只有前两种有转换路径，`/$name` 不会被 `expand.go` 或 `nativeSkillPrompt` 识别。
4. **`expandSkill` 只处理第一个文本块**：一个 prompt 里如果有多个文本块，只有第一个会被尝试展开。
5. **共享池与 Review 的取舍**：普通会话共享进程以降低启动成本；Review 必须独立进程，因为工具继承进程 cwd。修改连接装配逻辑时不要破坏这个区分。
6. **历史依赖标记**：跨后端恢复依赖提示词里的 `[acpcli session … turn …]` 标记。修改提示词构造或历史回放时，需要同步维护 `markPrompt` / `indexReplay`。
7. **测试约定**：`make test` 会跑竞态检测；真实 FUSE 用例需要 Linux、`/dev/fuse` 和 `fusermount3`。macOS 克隆用例需要 APFS 和启用 cgo 的构建。
