package claude

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes the Claude Code ACP entry point.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "claude", Name: "Claude Code", Command: []string{"claude-agent-acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Mode: "acceptEdits"},
			backend.ApprovalFull: {Mode: "bypassPermissions", Auto: true},
		},
	}
}
