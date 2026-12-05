// Package daemon serves ACP over a private Unix socket.
// It wires together backend definitions, shared process pools, and a per-connection session router;
// client-side stdio forwarding is handled by cmd/acp-router's connect subcommand.
package daemon
