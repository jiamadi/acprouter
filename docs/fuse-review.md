# FUSE Review Workspace Guide

[English](fuse-review.md) | [简体中文](fuse-review.zh-CN.md)

FUSE Review lets agents edit files and run commands inside a per-session in-process Linux FUSE copy-on-write mount, then sends plain text diffs back to Zed's **Review Changes** panel at the end of each turn instead of modifying your real workspace directly.

## 1. Prerequisites

- Linux with `/dev/fuse` accessible to the user running `acp-router daemon`
- `fusermount3` installed and on `PATH`
- An ACP client declaring `fs.writeTextFile` (Zed enables this)

Verify on the daemon machine:

```sh
ls -l /dev/fuse
command -v fusermount3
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

`internal/review` embeds an in-process copy-on-write (COW) FUSE filesystem built on `go-fuse/v2` instead of shelling out to `fuse-overlayfs`:

- **Live zero-cache lower reads**: For any path not overridden in `upper`, `Lookup`, `Getattr`, `Readdir`, `Readlink`, and read-only `Open` go directly to the real workspace (`source`) with `EntryTimeout=0`, `AttrTimeout=0`, `NegativeTimeout=0`, and no `FOPEN_KEEP_CACHE`. External workspace edits, new/deleted files, and `.git` updates (`git fetch`, `git checkout`, `git add`) become visible inside the mount immediately—even mid-turn—without copying untouched files into `upper`.
- **Isolated copy-on-write mutations**: Writable `Open`, `Create`, `Mkdir`, `Symlink`, `Link`, `Setattr`, `Unlink`, `Rmdir`, and `Rename` copy up / write strictly inside `upper` using `.wh.<name>` and `.wh..wh.opq` markers, never mutating the real workspace.
- **Turn lifecycle (`Begin` / `Finish`)**: `Begin` clears already-synced `refresh` paths and stale `upper/.git` overrides from `upper` (exposing the live real workspace cleanly again) and snapshots baselines; `Finish` diffs `upper` against the turn baseline:

```text
Real Workspace (lower: zero-cache live passthrough reads)
       │
       ▼
In-Process COW FUSE Mount (workspace.Mount, process cwd)
       │  agent writes, creates, deletes (.wh.*), renames land in upper
       ▼
Turn Finish (diff upper vs baseline)
       ├── UTF-8 text edits (<= 8 MiB) ──▶ fs/write_text_file ──▶ Zed Review Changes
       ├── Overlapping text conflicts ──▶ unified .patch in temp dir (manual git apply)
       └── .git updates (git add / commit) ──▶ synced back with baseline & symlink guards
```

### Why Review Uses 1:1 Unpooled Processes

Standard sessions share one backend process per provider via `internal/pool`. Review sessions intentionally bypass the pool and launch one dedicated backend process per active backend session (`internal/daemon/service.go`):
1. Many backend tools and spawned shell commands rely on the **OS process working directory (`cwd`)**, which can only point to a single mount per process.
2. Review rewrites `initialize` capabilities (`fs.readTextFile`, `fs.writeTextFile`, `terminal: false`) and intercepts file callbacks per session.
3. Unmounting the FUSE overlay safely waits until the session's backend process exits.

## 4. Writeback Rules & Patch Fallback

- **Supported writebacks**: Regular UTF-8 text files up to **8 MiB** (`review.MaxTextSize`) go through `fs/write_text_file`, with non-overlapping concurrent edits auto-merged via `git merge-file`. Binary file updates and `.git` changes sync directly when modified without blocking unrelated repositories. Existing file permissions are preserved, and symlinks require manual handling.
- **Deletions and renames**: Deleted files (including the old path of a rename) are removed directly from the workspace when unchanged externally, leaving no 0-byte placeholder files. Overlapping concurrent text edits produce a patch for manual review:

```sh
git apply --stat <patch-path>
git apply --check <patch-path>
git apply <patch-path>
```

- **Path rewriting**: `ToBackend` / `ToClient` and `reviewStream` rewrite overlay paths back to real workspace paths across ACP tool calls, `file://` URIs, and streaming text chunks so temporary mount paths never leak into Zed UI or session archives.
