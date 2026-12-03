package cursor

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes the Cursor ACP entry point.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "cursor", Name: "Cursor", Command: []string{"agent", "acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Args: []string{"--auto-review"}},
			backend.ApprovalFull: {Args: []string{"--force", "--trust"}, Auto: true},
		},
	}
}
