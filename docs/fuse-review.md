# FUSE Review Workspace Guide

[English](fuse-review.md) | [简体中文](fuse-review.zh-CN.md)

FUSE Review lets agents edit files and run commands inside a per-session Linux `fuse-overlayfs` mount, then sends plain text diffs back to Zed's **Review Changes** panel at the end of each turn instead of modifying your real workspace directly.

## 1. Prerequisites

- Linux with `/dev/fuse` accessible to the user running `acp-router daemon`
- `fuse-overlayfs` and `fusermount3` installed and on `PATH`
- An ACP client declaring `fs.writeTextFile` (Zed enables this)

Verify on the daemon machine:

```sh
ls -l /dev/fuse
command -v fuse-overlayfs fusermount3
```

## 2. Enabling Review Mode

Start the daemon (optionally with `--review` as the default, or override per connection on `connect`):

```sh
./bin/acp-router daemon --approval ask --prewarm cursor,codex
```

In Zed `settings.json`:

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

You can also pass `connect --review=false` to disable Review for a specific connection even if `daemon --review` is enabled.

## 3. How It Works

```text
Real Workspace (lowerdir, read-only to agent)
       │
       ▼
FUSE Overlay Mount (workspace.Mount, process cwd)
       │  agent edits & shell writes land in upperdir
       ▼
Turn Finish (diff upperdir vs baseline)
       ├── Edits to existing UTF-8 text (<= 8 MiB) ──▶ fs/write_text_file ──▶ Zed Review Changes
       ├── Additions + deletions / renames / conflicts ──▶ unified .patch in temp dir (manual git apply)
       └── .git updates (git add / commit) ──▶ synced back with baseline & symlink guards
```

### Why Review Uses 1:1 Unpooled Processes

Standard sessions share one backend process per provider via `internal/pool`. Review sessions intentionally bypass the pool and launch one dedicated backend process per active backend session (`internal/daemon/service.go`):
1. Many backend tools and spawned shell commands rely on the **OS process working directory (`cwd`)**, which can only point to a single mount per process.
2. Review rewrites `initialize` capabilities (`fs.readTextFile`, `fs.writeTextFile`, `terminal: false`) and intercepts file callbacks per session.
3. Unmounting the FUSE overlay safely waits until the session's backend process exits.

## 4. Writeback Rules & Patch Fallback

- **Supported writebacks**: Regular UTF-8 text files up to **8 MiB** (`review.MaxTextSize`). File mode changes, binary files, and symlinks are not written back automatically.
- **Deletions, renames, or concurrent edits**: When a turn deletes or renames text files, edits to existing text files still attempt writeback; new additions and deletions from that turn are exported together into one unified `.patch` in the system temp directory (so renames can be applied in full), and the patch path is returned in the turn result. Concurrent edits to real files also export a patch for manual review:

```sh
git apply --stat <patch-path>
git apply --check <patch-path>
git apply <patch-path>
```

- **Path rewriting**: `ToBackend` / `ToClient` and `reviewStream` rewrite overlay paths back to real workspace paths across ACP tool calls, `file://` URIs, and streaming text chunks so temporary mount paths never leak into Zed UI or session archives.
