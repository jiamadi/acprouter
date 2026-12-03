package antigravity

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes the Antigravity ACP entry point.
// agy acp prompts on every tool call unless launched with its own skip flag.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "antigravity", Name: "Antigravity", Command: []string{"agy", "acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Mode: "accept-edits"},
			backend.ApprovalFull: {Args: []string{"--dangerously-skip-permissions"}, Auto: true},
		},
	}
}
