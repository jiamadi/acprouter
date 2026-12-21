// Package backend launches ACP adapter processes and manages their transport and native sessions.
// External adapters run in isolated child process groups over stdio (entering cwd post-exec on Unix to avoid FUSE fork deadlocks)
// while embedded adapters (like Codex) run in-process over net.Pipe; both expose the same ACP Peer interface to upper layers.
package backend
