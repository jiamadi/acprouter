package pool

import (
	"context"
	"fmt"
	"os"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

// Prewarm exercises session/new as well as initialize, since some adapters
// initialize their runtime only on the first real session.
func (p *Pool) Prewarm(ctx context.Context) error {
	cwd, err := os.MkdirTemp("", "acpcli-prewarm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cwd)
	definition := p.Definition()
	process, err := backend.Start(ctx, cwd, &definition)
	if err != nil {
		return err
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
	_, _, rpcErr := process.OpenSession(acp.Decode[acp.Object](initialize), acp.Object{
		"cwd": acp.Raw(cwd), "mcpServers": acp.Raw([]any{}),
	}, "", nil)
	if rpcErr != nil {
		return fmt.Errorf("%s (ACP %d)", rpcErr.Message, rpcErr.Code)
	}
	return nil
}
