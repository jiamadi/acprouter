# FUSE Review 隔离工作区指南

[English](fuse-review.md) | [简体中文](fuse-review.zh-CN.md)

FUSE Review 模式基于内嵌 Linux FUSE 写时复制文件系统为每次会话提供隔离工作区：未修改的读取零缓存直通真实工作区，Agent 的读写和命令执行只落入临时 `upper` 层，回合结束后再由路由器提取文本改动，通过 `fs/write_text_file` 交给 Zed 的 **Review Changes** 面板审核，而不会直接改坏真实工作区。

## 1. 环境要求与平台支持

- 运行 `acp-router daemon` 的机器为 **Linux** 或 **Windows WSL2**，且当前用户可访问 `/dev/fuse`
- 已安装 `fusermount3` 并在 `PATH` 中（Ubuntu / Debian 可运行 `sudo apt install fuse3`）
- ACP 客户端声明了 `fs.writeTextFile` 能力（Zed 默认支持）

在 daemon 所在的 Linux / WSL2 环境检查：

```sh
ls -l /dev/fuse
command -v fusermount3
```

### 各平台支持现状

- **Linux**：原生完整支持。
- **Windows（通过 WSL2 使用）**：支持在 WSL2 内部直接运行（WSL2 内置真 Linux 内核与 `/dev/fuse`）。推荐使用步骤：
  1. 在 Windows 管理员 PowerShell 中运行 `wsl --install`（按提示重启后进入 Ubuntu 等 WSL2 发行版）。
  2. 在 WSL2 终端安装 `fuse3`（`sudo apt update && sudo apt install -y fuse3`）、Go 以及所需后端 CLI（如 `codex`、`claude`、`cursor` 等）。
  3. 代码仓库请放在 **WSL2 的 Linux 目录**（例如 `~/code/repo`），不要放在 `/mnt/c/...`，以免经由 9P 访问 NTFS 带来明显性能损耗以及权限/文件锁差异。
  4. 在 WSL2 内编译并启动 `acp-router`，然后用 Windows 版 Zed 通过 **WSL Remote** 打开该 WSL2 目录（暂不支持在未走 WSL Remote 时用 Windows 本机打开 `C:\...` 目录并跨 `wsl.exe` 调用，因为当前未实现 `C:\` ↔ `/mnt/<drive>` 路径双向改写）。
- **macOS 与纯原生 Windows**：**当前暂不支持。**
  - **macOS** 不自带 `/dev/fuse`（使用 `macFUSE` 需手动安装并放开内核扩展安全策略；免驱动的 APFS `clonefile` 或内嵌本地 NFSv3 环回挂载方案已列入 TODO，尚未实现）。
  - **纯原生 Windows** 没有 POSIX `/dev/fuse`（ProjFS / WinFsp / 沙盒副本方案尚未实现）。
  - 同时当前 `internal/review` 直接引用了 `go-fuse/v2` 与 Linux 系统调用，未做非 Linux 编译隔离，因此暂不支持直接编译 macOS / Windows 二进制。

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

`internal/review` 使用基于 `go-fuse/v2` 的进程内写时复制（COW）FUSE 文件系统，替代了原先的外部 `fuse-overlayfs` 进程：

- **未覆盖路径零缓存直通读取**：只要路径尚未被写入 `upper`，`Lookup`、`Getattr`、`Readdir`、`Readlink` 与只读 `Open` 会直接透传读取真实工作区（`source`），同时将 `EntryTimeout`、`AttrTimeout`、`NegativeTimeout` 全部设为 `0` 且不开启 `FOPEN_KEEP_CACHE`。外部编辑器修改、文件增删以及后台 `.git` 操作（如 `git fetch`、`git checkout`、`git add`）**在回合进行中也能实时可见**，且不会把未改动文件复制进 `upper`。
- **写时复制与写入隔离**：写模式 `Open`、`Create`、`Mkdir`、`Symlink`、`Link`、`Setattr`、`Unlink`、`Rmdir` 及 `Rename` 只在 `upper` 目录执行 copy-up 与落盘，并使用 `.wh.<name>` / `.wh..wh.opq` 标记删除，绝不直接改动真实工作区。
- **回合清理与回写（`Begin` / `Finish`）**：`Begin` 会清理 `upper` 中已完成回写的 `refresh` 条目及残留 `upper/.git` 覆盖（恢复直通真实仓库）并记录基线；`Finish` 对比 `upper` 与回合基线：

```text
真实工作区（lower：零缓存实时透传读取，对 Agent 只读）
       │
       ▼
内嵌 COW FUSE 挂载目录（workspace.Mount，作为后端进程 cwd）
       │  Agent 写入、新建、删除（.wh.*）、重命名全部隔离在 upper
       ▼
回合结束（对比 upper 与回合基线）
       ├── UTF-8 文本编辑（<= 8 MiB）──▶ fs/write_text_file ──▶ Zed Review Changes
       ├── 重叠文本并发冲突 ──▶ 导出 .patch 到临时目录（手动 git apply）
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
