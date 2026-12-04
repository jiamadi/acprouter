package backend_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

func TestEmbeddedAdapterCloseUnblocksTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	process, err := backend.Start(ctx, t.TempDir(), &backend.Definition{ID: "embedded-test",
		Run: func(_ context.Context, _ string, in io.Reader, _ io.Writer) error {
			_, err := io.Copy(io.Discard, in)
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- process.Serve(func(acp.Message) {}) }()
	process.Close()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("adapter did not shut down")
	}
}

func TestOpenSessionRejectsUnsupportedRestore(t *testing.T) {
	input, serverOutput := io.Pipe()
	serverInput, output := io.Pipe()
	t.Cleanup(func() {
		_ = input.Close()
		_ = serverInput.Close()
		_ = serverOutput.Close()
		_ = output.Close()
	})
	client, server := acp.NewPeer(input, output), acp.NewPeer(serverInput, serverOutput)
	unexpected := make(chan string, 1)
	go func() {
		_ = server.Read(func(msg acp.Message) {
			if msg.Method == "initialize" {
				server.Reply(msg.ID, acp.Raw(map[string]int{"protocolVersion": 1}), nil)
				return
			}
			unexpected <- msg.Method
			server.Reply(msg.ID, nil, acp.Failure(-32601, "unexpected method"))
		})
	}()
	go func() { _ = client.Read(func(acp.Message) {}) }()
	process := &backend.Process{Peer: client, Context: context.Background()}
	_, _, err := process.OpenSession(acp.Object{"protocolVersion": acp.Raw(1)}, acp.Object{}, "existing", func() {
		t.Error("replay must not start when the backend omits loadSession")
	})
	if err == nil || err.Message != "backend does not support session/load" {
		t.Fatalf("restore error = %+v", err)
	}
	select {
	case method := <-unexpected:
		t.Fatalf("unsupported restore issued %s", method)
	default:
	}
}
