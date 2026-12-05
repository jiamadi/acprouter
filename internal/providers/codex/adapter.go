package codex

import (
	"context"
	"io"
	"os"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/codexacp"

	"github.com/jiamadi/acpcli/internal/backend"
)

// Definition uses the embedded Go ACP adapter, reusing the local Codex installation and login.
// Command is left empty so backend.Start runs the in-process adapter branch.
func Definition() backend.Definition {
	return backend.Definition{
		ID: "codex", Name: "Codex", Run: serve,
		Approvals: map[string]backend.Approval{
			backend.ApprovalEdit: {Mode: "agent"},
			backend.ApprovalFull: {Mode: "agent-full-access", Auto: true},
		},
	}
}

func serve(ctx context.Context, cwd string, in io.Reader, out io.Writer) error {
	return codexacp.Serve(ctx, in, out, codexacp.Config{
		CodexPath: os.Getenv("CODEX_PATH"),
		Spawn: func(spec appserver.Spec) (appserver.Proc, error) {
			spec.Dir = cwd
			return appserver.Exec(spec)
		},
	})
}
