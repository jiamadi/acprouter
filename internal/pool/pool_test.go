package pool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/pool"
)

func TestSharedBackendReplaysHistoryWhileClientIsBusy(t *testing.T) {
	const count = 256
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	replayed := make(chan struct{})
	shared := pool.New(ctx, backend.Definition{ID: "mock", Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
		peer := acp.NewPeer(in, out)
		return peer.Read(func(msg acp.Message) {
			switch msg.Method {
			case "initialize":
				peer.Reply(msg.ID, acp.Raw(map[string]int{"protocolVersion": 1}), nil)
			case "session/load":
				for i := range count {
					_ = peer.Send(acp.Message{Method: "session/update", Params: acp.Raw(map[string]any{
						"sessionId": nativeSessionID(msg), "index": i,
					})})
				}
				peer.Reply(msg.ID, acp.Raw(acp.Object{}), nil)
				close(replayed)
			case "session/close":
				peer.Reply(msg.ID, acp.Raw(acp.Object{}), nil)
			}
		})
	}}, t.TempDir())
	client, server := net.Pipe()
	deadline, _ := ctx.Deadline()
	_ = client.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		_ = shared.Definition().Run(ctx, "", server, server)
	}()
	defer func() {
		_ = client.Close()
		cancel()
		<-done
		shared.Wait()
	}()

	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	send := func(id int, method string, params json.RawMessage) {
		t.Helper()
		if err := enc.Encode(acp.Message{Version: "2.0", ID: acp.Raw(id), Method: method, Params: params}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() acp.Message {
		t.Helper()
		var msg acp.Message
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if msg.Error != nil {
			t.Fatal(msg.Error)
		}
		return msg
	}
	send(1, "initialize", acp.Raw(acp.Object{"protocolVersion": acp.Raw(1)}))
	read()
	send(2, "session/load", acp.Raw(map[string]string{"sessionId": "existing"}))
	// Avoid reading client traffic until the backend finishes pushing replay
	// so we verify replay and the RPC response are batched atomically ahead of live updates.
	select {
	case <-replayed:
	case <-ctx.Done():
		t.Fatal("backend did not finish replaying")
	}
	for i := range count {
		msg := read()
		params := acp.Decode[acp.Object](msg.Params)
		if msg.Method != "session/update" || nativeSessionID(msg) != "existing" || acp.Decode[int](params["index"]) != i {
			t.Fatalf("unexpected history update at %d: %+v", i, msg)
		}
	}
	if response := read(); acp.Decode[int](response.ID) != 2 {
		t.Fatalf("expected load response after history, got %+v", response)
	}
}

func TestSharedBackendRoutesApprovalsByNativeSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var starts atomic.Int32
	var sessions atomic.Int32
	workspace := t.TempDir()
	shared := pool.New(ctx, backend.Definition{ID: "mock", Run: func(ctx context.Context, _ string, in io.Reader, out io.Writer) error {
		starts.Add(1)
		peer := acp.NewPeer(in, out)
		var prompts sync.WaitGroup
		defer prompts.Wait()
		return peer.Read(func(msg acp.Message) {
			switch msg.Method {
			case "initialize":
				peer.Reply(msg.ID, acp.Raw(map[string]int{"protocolVersion": 1}), nil)
			case "session/new":
				id := fmt.Sprint(sessions.Add(1))
				for _, nativeID := range []string{"unattached", id} {
					_ = peer.Send(acp.Message{Method: "session/update", Params: acp.Raw(map[string]any{
						"sessionId": nativeID,
						"update":    map[string]string{"sessionUpdate": "available_commands_update"},
					})})
				}
				peer.Reply(msg.ID, acp.Raw(map[string]string{"sessionId": id}), nil)
			case "session/prompt":
				prompts.Go(func() {
					id := nativeSessionID(msg)
					result, err := peer.Call(ctx, "session/request_permission", acp.Raw(map[string]string{"sessionId": id}))
					peer.Reply(msg.ID, result, err)
				})
			case "session/close":
				peer.Reply(msg.ID, acp.Raw(acp.Object{}), nil)
			}
		})
	}}, workspace)
	defer func() {
		cancel()
		shared.Wait()
	}()
	definition := shared.Definition()

	open := func(workspace string) (*backend.Process, string) {
		p, err := backend.Start(ctx, workspace, &definition)
		if err != nil {
			t.Fatal(err)
		}
		ready := make(chan string, 1)
		startup := make(chan string, 2)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = p.Serve(func(msg acp.Message) {
				if msg.ID == nil {
					startup <- nativeSessionID(msg)
					return
				}
				select {
				case id := <-ready:
					if got := nativeSessionID(msg); got != id {
						t.Errorf("received approval for session %s, expected %s", got, id)
					}
					ready <- id
					p.Peer.Reply(msg.ID, acp.Raw(map[string]string{"approvalHandledBy": id}), nil)
				case <-ctx.Done():
					t.Error("approval received before session opened")
				}
			})
		}()
		t.Cleanup(func() {
			p.Close()
			<-done
		})
		_, id, rpcErr := p.OpenSession(acp.Object{"protocolVersion": acp.Raw(1)}, acp.Object{}, "", nil)
		if rpcErr != nil {
			t.Fatal(rpcErr)
		}
		ready <- id
		if len(startup) != 1 || <-startup != id {
			t.Fatal("startup metadata was not isolated by native session ID")
		}
		return p, id
	}
	first, one := open(workspace)
	second, two := open(t.TempDir())
	var prompts sync.WaitGroup
	for p, id := range map[*backend.Process]string{first: one, second: two} {
		prompts.Go(func() {
			reply, rpcErr := p.Peer.Call(ctx, "session/prompt", acp.Raw(map[string]string{"sessionId": id}))
			if rpcErr != nil || acp.Decode[string](acp.Decode[acp.Object](reply)["approvalHandledBy"]) != id {
				t.Errorf("session %s got response %s, error %v", id, reply, rpcErr)
			}
		})
	}
	prompts.Wait()
	if count := starts.Load(); count != 1 {
		t.Fatalf("started %d backend processes, want 1", count)
	}
}

func nativeSessionID(msg acp.Message) string {
	return acp.Decode[string](acp.Decode[acp.Object](msg.Params)["sessionId"])
}
