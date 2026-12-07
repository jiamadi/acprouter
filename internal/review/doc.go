// Package review provides an isolated in-process Go FUSE copy-on-write overlay workspace for each backend session.
// It mounts a zero-cache passthrough lower view over the real workspace so external changes appear live without copying
// untouched files, keeps all agent writes isolated in upper, diffs changes at turn end, sends plain text edits back
// to the client for review, and exports patches when manual handling is required.
package review
