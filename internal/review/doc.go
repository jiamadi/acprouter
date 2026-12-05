// Package review provides an isolated FUSE overlay workspace for each backend session.
// It creates and unmounts overlays, rewrites paths bidirectionally in ACP messages, diffs changes at the end of a turn,
// sends plain text edits back to the client for review, and exports patches when manual handling is required.
package review
