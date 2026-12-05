package antigravity

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes Antigravity's ACP entry point and launch options per approval level.
// agy acp prompts on every tool call by default, so full mode must pass its skip-permissions flag.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "antigravity", Name: "Antigravity", Command: []string{"agy", "acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Mode: "accept-edits"},
			backend.ApprovalFull: {Args: []string{"--dangerously-skip-permissions"}, Auto: true},
		},
	}
}
