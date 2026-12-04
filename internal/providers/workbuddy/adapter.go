package workbuddy

import "github.com/jiamadi/acpcli/internal/backend"

// Definition describes the native WorkBuddy Code ACP entry point.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "workbuddy", Name: "WorkBuddy Code", Command: []string{"codebuddy", "--acp"},
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Args: []string{"--permission-mode", "acceptEdits"}},
		},
	}
}
