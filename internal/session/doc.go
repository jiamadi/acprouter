// Package session handles ACP client session routing, backend selection, history, and session persistence.
// Each client connection has a router and each unified session has a session instance;
// this package also maintains bindings between unified session IDs and native backend session IDs as well as cross-backend handoffs.
//
// Files by responsibility:
//
// Connection entry and request dispatch:
//   - serve.go: entry point Serve, Options, and connection-scoped router (active session map, front Peer, and shutdown cleanup).
//   - router.go: handle parses front-end ACP messages, handles initialize, and serializes or defers per-session requests.
//   - requests.go: request dispatches session-level methods (close, replace_backend, unified model, backend switch, config, and prompt).
//   - pending.go: tracks busy/started/lock state, deduplicates and defers option updates while busy with optimistic replies (tryDeferOption / finishPending).
//
// Session lifecycle and persistence:
//   - lifecycle.go: defines session state and implements session/new, session/list, session/load, and fallback handling.
//   - registry.go: Registry coordinates cross-connection session ownership so reconnecting clients can detach and reclaim active sessions.
//   - session_store.go: Store atomically reads/writes session metadata JSON and uses .locks file locks to prevent concurrent writes.
//
// Backend connections, models, and config mapping:
//   - backend_session.go: connection wraps a backend link; openBackend starts/resumes backends and sets up Review mounts and stream buffering.
//   - backend_selection.go: selectBackend switches backends before the first prompt, reuses warm connections, activates backends, and saves bindings.
//   - config.go: builds acpcli/backend options, maps model IDs to/from "<backend>/<nativeID>", and snapshots configuration.
//   - models.go: builds the unified acpcli/model menu from ModelCatalog in daemon mode and implements intra-/cross-backend model switching.
//
// Prompt turns, event forwarding, and helpers:
//   - turn.go: promptTurn manages prompt cancellation; prompt coordinates Review turn diff/writeback, turn markers/handoff injection, and history tracking.
//   - events.go: fromBackend handles backend callbacks (auto-approve, revealing hidden tools, Review file I/O) and streaming update forwarding.
//   - review_stream.go: buffers agent_message_chunk and agent_thought_chunk in Review mode so overlay paths split across chunks are rewritten cleanly.
//   - handoff.go: records recent turn text and formats quoted context for cross-backend handoffs (handoffText).
//   - history.go: injects turn markers (markPrompt), splits/replays native history per turn, and supports local archive replay.
//   - skills.go: merges workspace skills and backend $name slash commands, and expands prompts or restores $name before sending.
//   - toolfilter.go: parses --hide-tools kinds and filters hidden tool_call / tool_call_update events (revealing cards if permission is required).
package session
