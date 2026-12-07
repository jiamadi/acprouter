// Package review provides per-session copy-on-write workspaces for backend tools.
// Linux uses an in-process FUSE overlay with live lower reads. macOS uses APFS
// clones and FSEvents to synchronize clean paths at turn boundaries. Both backends
// rewrite ACP paths and send text changes to the client for review.
package review
