// Package pool shares a single backend process across multiple ACP clients and routes messages by native session ID.
// To callers, a pool looks like a regular ACP backend: initialize returns the shared process capabilities,
// session/new and session/load register session ownership, and notifications/callbacks route only to the owning client.
package pool
