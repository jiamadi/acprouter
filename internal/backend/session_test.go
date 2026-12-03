package backend

import (
	"context"
	"io"
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
)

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
	process := &Process{Peer: client, Context: context.Background()}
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
