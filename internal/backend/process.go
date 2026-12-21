package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/jiamadi/acpcli/internal/acp"
)

const (
	ApprovalAsk  = "ask"
	ApprovalEdit = "edit"
	ApprovalFull = "full"
)

// Approval describes how a backend enforces an acpcli approval level.
// Args are appended to the launch command; Mode is sent via session/set_config_option;
// Auto lets the router answer session/request_permission directly instead of prompting the client.
// Backends may use any combination of these mechanisms depending on what they support.
type Approval struct {
	Level string
	Args  []string
	Mode  string
	Auto  bool
}

type Definition struct {
	ID, Name  string
	Command   []string
	Run       func(context.Context, string, io.Reader, io.Writer) error
	Approvals map[string]Approval
	Approval  Approval
}

// Process holds a running adapter environment and its ACP transport channel.
// Close is idempotent: it cancels the context, stops the process, and closes the pipes so blocked reads/writes unblock.
type Process struct {
	Peer            *acp.Peer
	Context         context.Context
	EmbeddedContext bool
	cancel          context.CancelFunc
	stop            func()
	wait            func() error
	stdin           io.WriteCloser
	stdout          io.ReadCloser
	closeOnce       sync.Once
}

func (p *Process) Close() {
	p.closeOnce.Do(func() {
		p.cancel()
		if p.stop != nil {
			p.stop()
		}
		_ = p.stdin.Close()
		_ = p.stdout.Close()
	})
}

func (p *Process) Serve(handle func(acp.Message)) error {
	err := p.Peer.Read(handle)
	p.Close()
	if runErr := p.wait(); runErr != nil && !errors.Is(runErr, context.Canceled) && p.stop == nil {
		return runErr
	}
	return err
}

// Start launches an adapter according to Definition.
// When Command is non-empty it spawns an external child process; otherwise startEmbedded runs an in-process Go adapter.
// cwd is cleaned into an absolute path because Review mode relies on it for the tool workspace.
func Start(ctx context.Context, cwd string, b *Definition) (*Process, error) {
	if len(b.Command) == 0 && b.Run != nil {
		return startEmbedded(ctx, filepath.Clean(cwd), b), nil
	}
	if len(b.Command) == 0 || b.Command[0] == "" {
		return nil, fmt.Errorf("%s has no executable", b.ID)
	}
	cleanCwd := filepath.Clean(cwd)
	ctx, cancel := context.WithCancel(ctx)
	cmd, err := newProcessCommand(ctx, cleanCwd, b.Command)
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		cancel()
		return nil, err
	}
	return &Process{Peer: acp.NewPeer(stdout, stdin), Context: ctx, cancel: cancel, stop: func() { _ = killProcessGroup(cmd.Process) }, wait: cmd.Wait, stdin: stdin, stdout: stdout}, nil
}

// startEmbedded connects an ACP Peer to an in-process adapter over net.Pipe.
// Closing the pipe unblocks reads/writes first, and Serve then waits for the adapter's cleanup to finish.
func startEmbedded(ctx context.Context, cwd string, b *Definition) *Process {
	ctx, cancel := context.WithCancel(ctx)
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() {
		err := b.Run(ctx, cwd, server, server)
		_ = server.Close()
		done <- err
	}()
	stopOnCancel := context.AfterFunc(ctx, func() { _ = client.Close() })
	return &Process{
		Peer: acp.NewPeer(client, client), Context: ctx, cancel: cancel,
		stdin: client, stdout: client,
		wait: func() error { defer stopOnCancel(); return <-done },
	}
}
