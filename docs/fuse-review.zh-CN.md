# FUSE Review 隔离工作区指南

[English](fuse-review.md) | [简体中文](fuse-review.zh-CN.md)

FUSE Review 模式基于 Linux `fuse-overlayfs` 为每次会话提供隔离工作区：Agent 的读写和命令执行只落入临时 `upper` 层，回合结束后再由路由器提取文本改动，通过 `fs/write_text_file` 交给 Zed 的 **Review Changes** 面板审核，而不会直接改坏真实工作区。

## 1. 环境要求

- 运行 `acp-router daemon` 的机器为 Linux，且当前用户可访问 `/dev/fuse`
- 已安装 `fuse-overlayfs` 和 `fusermount3` 并在 `PATH` 中
- ACP 客户端声明了 `fs.writeTextFile` 能力（Zed 默认支持）

在 daemon 所在机器检查：

```sh
ls -l /dev/fuse
command -v fuse-overlayfs fusermount3
```

## 2. 启用方式

启动 `daemon`：

```sh
./bin/acp-router daemon --approval ask --prewarm cursor,codex
```

在 Zed `settings.json` 中为连接开启 `--review`：

```json
{
  "agent_servers": {
    "acp-router": {
      "type": "custom",
      "command": "/absolute/path/to/acp-router/bin/acp-router",
      "args": ["connect", "--backend", "cursor", "--review"]
    }
  }
}
```

也可以用 `daemon --review` 全局默认开启，然后在某个连接上用 `connect --review=false` 单独关闭。

## 3. 工作原理

```text
真实工作区（lowerdir，对 Agent 只读）
       │
       ▼
FUSE Overlay 挂载目录（workspace.Mount，作为后端进程 cwd）
       │  Agent 文件修改与 shell 写入全部落入 upperdir
       ▼
回合结束（对比 upperdir 与回合基线）
       ├── 已有 UTF-8 文本编辑（<= 8 MiB）──▶ fs/write_text_file ──▶ Zed Review Changes
       ├── 文本并发冲突 ──▶ 导出 .patch 到临时目录（手动 git apply）
       └── .git 改动（git add / commit）──▶ 校验基线与符号链接后同步回真实仓库
```

### 为什么 Review 会话使用 1 对 1 独立进程

普通会话通过 `internal/pool` 让每种后端共用 1 个进程；而 Review 模式会主动绕过共享池，为每条活动后端会话单起进程（见 `internal/daemon/service.go`）：
1. 许多后端工具和 shell 子进程会直接继承**操作系统进程的工作目录（`cwd`）**，一个进程同时只能有一个 `cwd`。
2. Review 模式需要改写 `initialize` 能力声明（`fs.readTextFile` / `fs.writeTextFile`、`terminal: false`）并按会话拦截文件读写回调。
3. 会话关闭时必须等对应后端进程彻底退出，才能安全用 `fusermount3` 卸载挂载。

## 4. 回写规则与补丁兜底

- **自动回写范围**：单个不超过 **8 MiB** 的普通 UTF-8 文本文件通过 `fs/write_text_file` 送入编辑器 Review，非重叠的并发编辑会先通过 `git merge-file` 自动三方合并。二进制文件改动与发生变更的 `.git` 目录直接同步写回（不阻断无关子仓库）。已有文件保留原权限，符号链接需手动处理。
- **删除和重命名**：在正式分区未并发修改的前提下，被删除的文件（含重命名的旧路径）会直接从真实工作区删除，不再保留 0 字节空文件；重命名的新文件则正常走文本回写。重叠的文本并发编辑会导出补丁供人工审核：

```sh
git apply --stat <补丁路径>
git apply --check <补丁路径>
git apply <补丁路径>
```

- **路径双向改写**：`ToBackend` / `ToClient` 与流式缓冲 `reviewStream` 会把跨 chunk 的挂载路径和 `file://` URI 实时改写回真实路径，避免临时挂载路径泄漏到 Zed 界面或会话归档中。
