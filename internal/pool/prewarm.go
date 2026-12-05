package pool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

// Prewarm executes both initialize and session/new.
// Some adapters only finish initializing their runtime when the first real session opens,
// so initialize alone is not sufficient to warm them up.
func (p *Pool) Prewarm(ctx context.Context) error {
	_, err := DiscoverCatalog(ctx, p.Definition())
	return err
}

// DiscoverCatalog opens a short-lived session in a temporary directory solely to fetch native model config options.
// The temporary directory is cleaned up with the session so prewarming never touches the user's workspace.
func DiscoverCatalog(ctx context.Context, definition backend.Definition) (json.RawMessage, error) {
	cwd, err := os.MkdirTemp("", "acpcli-prewarm-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cwd)
	process, err := backend.Start(ctx, cwd, &definition)
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = process.Serve(func(msg acp.Message) {
			if msg.ID != nil {
				process.Peer.Reply(msg.ID, nil, acp.Failure(-32601, "prewarming does not run tools"))
			}
		})
	}()
	defer func() {
		process.Close()
		<-done
	}()
	result, _, rpcErr := process.OpenSession(acp.Decode[acp.Object](initialize), acp.Object{
		"cwd": acp.Raw(cwd), "mcpServers": acp.Raw([]any{}),
	}, "", nil)
	if rpcErr != nil {
		return nil, fmt.Errorf("%s (ACP %d)", rpcErr.Message, rpcErr.Code)
	}
	return result["configOptions"], nil
}
