# ACP Router

> 一个基于 [Agent Client Protocol (ACP)](https://agentclientprotocol.com/) 的统一代理路由器，在 Zed 等 ACP 客户端中同时使用 **Claude Code**、**Codex**、**Cursor**、**Antigravity** 和 **WorkBuddy Code**。

[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](go.mod)
[![Protocol](https://img.shields.io/badge/ACP-v1-5B46F6)](https://agentclientprotocol.com/)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

[English](README.md) | **简体中文**

---

## 为什么用 ACP Router？

不需要在 Zed 里为每个 AI CLI 单独配置 External Agent、分别维护会话历史和启动参数，**ACP Router**（`acp-router`）通过一个后台常驻服务把它们统一起来：

- **一个入口，多后端切换**：发送首条消息前按线程选择后端，或在对话过程中直接通过统一模型菜单跨后端切换模型，同时保持稳定的统一 `sessionId`。
- **常驻服务与共享进程池**：`acp-router daemon` 为每种后端维护一个常驻共享进程（`internal/pool`），跨工作区、跨窗口复用，省去反复冷启动和握手耗时。
- **会话持久化与跨后端交接**：支持 `reference`（拼接后端原生回放）和 `archive`（本地归档回放）两种历史模式；跨后端切换时自动注入近期未同步对话作为引用上下文。
- **Linux FUSE Review 隔离模式**：可选为每条会话挂载独立的内嵌写时复制 FUSE 工作区（`go-fuse`，`connect --review`），未修改读取零缓存直通真实目录，回合结束后只把普通 UTF-8 文本改动回写到 Zed 的 **Review Changes** 面板审核。
- **统一审批、工具过滤、图片与 Skill**：统一控制 `ask` / `edit` / `full` 审批层级，按类别隐藏工具卡（`--hide-tools`），原样透传图片附件，并将工作区 `.claude/skills/` 发布为斜杠命令。

<p align="center">
  <img src="docs/assets/unified-model-selector.jpg" alt="Zed 中的跨后端统一模型选择器" width="420">
</p>

---

## 支持的后端

| 后端 | `--backend` 取值 | 默认启动方式 | 命令覆盖变量 |
| --- | --- | --- | --- |
| [Claude Code](https://github.com/agentclientprotocol/claude-agent-acp) | `claude` | `claude-agent-acp` | `ACPCLI_CLAUDE_COMMAND` |
| [Codex](https://pkg.go.dev/github.com/afrase/codex-acp-go) | `codex` | 内嵌 Go 适配器启动 `codex app-server` | `ACPCLI_CODEX_COMMAND` |
| [Cursor](https://cursor.com/docs/cli/acp) | `cursor` | `agent acp` | `ACPCLI_CURSOR_COMMAND` |
| [Antigravity](https://antigravity.google/docs/cli/acp/) | `antigravity` | `agy acp` | `ACPCLI_ANTIGRAVITY_COMMAND` |
| [WorkBuddy Code](https://www.codebuddy.cn/docs/cli/acp) | `workbuddy` | `codebuddy --acp` | `ACPCLI_WORKBUDDY_COMMAND` |

各后端均直接沿用本机已有的登录态与凭据。

---

## 快速开始

### 前置条件

- **操作系统**：支持 **Linux** 原生环境，或 **Windows（通过 WSL2）**。**macOS** 与**纯原生 Windows（`.exe`）当前暂不支持**（`internal/review` 目前直接依赖 Linux `/dev/fuse`、`fusermount3` 及 `go-fuse` 的 Linux 系统调用）。
- **Go 1.26+**、**Make** 和 [Zed](https://zed.dev/docs/ai/external-agents)（或其他 ACP v1 客户端）
- 至少安装并登录上述一个后端 CLI
- *（可选，仅 FUSE Review 模式需要）* 可用 `/dev/fuse` 与 `fusermount3`（Ubuntu / Debian / WSL2 可通过 `sudo apt install fuse3` 安装；WSL2 具体用法见 [FUSE Review 隔离工作区指南](docs/fuse-review.zh-CN.md)）

### 1. 构建

```sh
git clone https://github.com/jiamadi/acprouter.git
cd acprouter
make build
```

编译产物位于 `./bin/acp-router`。

### 2. 启动常驻服务（daemon）

手动启动（初次试用可加 `--prewarm ""` 跳过预热）：

```sh
./bin/acp-router daemon --approval ask --prewarm ""
```

或使用仓库自带脚本自动构建、清理旧进程并在后台启动（日志输出到 `logs/acpcli.log`）：

```sh
bash start.sh
# 也可通过环境变量临时覆盖默认参数：
ACPCLI_HISTORY=archive ACPCLI_PREWARM=codex bash start.sh
```

看到 `logs/acpcli.log` 中输出 `daemon listening` 后即可连接。

### 3. 配置 Zed

在 Zed 的 `settings.json` 中配置 `agent_servers`（完整示例见 [config/zed-settings.json](config/zed-settings.json)）：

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

### 4. 开始对话

在 Zed 打开 **Agent Panel**，新建 **acp-router** 线程，在 **Model** 菜单选择模型即可发送消息。也可以随时在终端查看本地保存的会话记录：

```sh
./bin/acp-router session list
```

---

## 架构概览

```mermaid
flowchart LR
    Zed["Zed Agent Panel"] <-->|"ACP · stdio"| Connect["acp-router connect"]
    Connect <-->|"Unix socket"| Daemon["acp-router daemon"]
    Daemon --> Router["每连接会话路由"]
    Router --> Store["会话注册表 (JSON)"]
    Router -->|"普通会话"| Pool["共享后端池（每类 CLI 一个）"]
    Router -->|"Review 会话"| Isolated["独立后端进程"]
    Isolated --> Overlay["内嵌 COW FUSE（go-fuse）"]
    Workspace["真实工作区"] -->|"零缓存直通读（lower）"| Overlay
    Overlay -->|"回合结束 upper diff"| Router
    Router -.->|"fs/write_text_file"| Zed
```

---

## 详细文档

| 主题 | 简体中文 | English |
| --- | --- | --- |
| 配置参数、审批策略、Skill 与 SSH 远程指南 | [docs/configuration.zh-CN.md](docs/configuration.zh-CN.md) | [docs/configuration.md](docs/configuration.md) |
| FUSE Review 隔离工作区指南 | [docs/fuse-review.zh-CN.md](docs/fuse-review.zh-CN.md) | [docs/fuse-review.md](docs/fuse-review.md) |
| 架构设计与包职责说明 | [docs/architecture.zh-CN.md](docs/architecture.zh-CN.md) | [docs/architecture.md](docs/architecture.md) |

---

## 待办与规划

- [ ] **macOS 与原生 Windows 支持**：拆分 `go-fuse` 的 Linux 编译约束，先恢复 macOS/Windows 下普通（非 `--review`）模式的编译与运行，并补充 macOS 免内核扩展的 Review 隔离方案（如 APFS `clonefile` 写时复制沙盒或纯 Go 本地 NFSv3 环回挂载）以及 Windows 原生路径桥接/沙盒兜底。
- [ ] **Review 挂载回收与草稿保留 7 天**：会话关闭或断线后保存未确认写回的文本改动、基线和删除记录并回收临时挂载；daemon 启动和运行期清理无主挂载，7 天内续聊可恢复草稿，过期自动清理。
- [ ] **Review FUSE 查找与路径解析性能优化**：将 `cowNode.Lookup` 热路径改为 `RLock`（仅新建子节点或 copy-up 提升时升级写锁），并在上级目录于 `upper` 中不存在时让 `resolveLocked` 直接短路回退到 `lower`。
- [ ] **WorkBuddy 共享 Skill**：发现 `~/.agents/skills/` 中可手动调用的 Skill 并注册到 Zed 斜杠菜单，支持带参数调用。
- [ ] **架构整理**：
  - 合并 Review 写回与补丁导出的重复文件基线/内容/权限校验。
  - 合并模型切换与 `session/replace_backend` 的后端准备、绑定持久化、激活与失败回滚逻辑。
  - 统一斜杠菜单展示与 Skill 调用解析规则。
- [ ] **面向 Agent CLI 的轻量 FUSE 项目挂载（`go-fuse`）**：本机提供项目文件服务，通过 SSH 将工作区挂载给远端 Codex、Cursor 和 Antigravity，支持排除规则。
- [ ] **终端 Agent CLI（`acp-router chat`）**：支持直接在终端创建或 `--resume <session-id>` 恢复会话，与 Zed 共用后端、模型、Skill 和会话注册表。
- [ ] **通过 SSH 使用远端 CLI**：支持 `ssh user@host` 连接，自动发现远端 ACP 适配器（首批支持 `codex-acp`），通过 SSH stdio 桥接 Zed 与远端仓库。

---

## 开发与贡献

```sh
make vet
make test    # 运行 go test -race ./...
make build
```

新增后端适配时，在 [`internal/providers/`](internal/providers/) 新增子包并在 [`internal/providers/registry.go`](internal/providers/registry.go) 注册，随后验证会话创建、模型配置、流式回复与会话恢复。

---

## 开源协议

本项目基于 [MIT License](LICENSE) 开源。
