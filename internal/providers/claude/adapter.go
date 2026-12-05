package claude

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes Claude Code's ACP entry point, default command, and session modes per approval level.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "claude", Name: "Claude Code", Command: []string{"claude-agent-acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Mode: "acceptEdits"},
			backend.ApprovalFull: {Mode: "bypassPermissions", Auto: true},
		},
	}
}
