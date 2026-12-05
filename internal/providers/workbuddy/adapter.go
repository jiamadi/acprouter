package workbuddy

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes WorkBuddy Code's native ACP entry point and the permission mode for edit level.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "workbuddy", Name: "WorkBuddy Code", Command: []string{"codebuddy", "--acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Args: []string{"--permission-mode", "acceptEdits"}},
		},
	}
}
