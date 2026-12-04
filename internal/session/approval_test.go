package session

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

func TestFullApprovalAnswersPermission(t *testing.T) {
	if os.Getenv("ACPCLI_TEST_HELPER") == "approval" {
		mockApprovalBackend()
		os.Exit(0)
	}
	t.Setenv("ACPCLI_TEST_HELPER", "approval")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	routerIn, clientOut := io.Pipe()
	clientIn, routerOut := io.Pipe()
	client := acp.NewPeer(clientIn, clientOut)
	list := []backend.Definition{{
		ID: "antigravity", Name: "Antigravity", Approval: backend.Approval{Level: backend.ApprovalFull, Auto: true},
		Command: []string{executable, "-test.run=^TestFullApprovalAnswersPermission$", "--"},
	}}
	r := &router{ctx: ctx, front: acp.NewPeer(routerIn, routerOut), backends: list, defaultBackend: &list[0], store: Store(t.TempDir()), sessions: make(map[string]*session), options: Options{HideTools: []string{"read"}}}
	done := make(chan struct{})
	go func() {
		_ = r.front.Read(r.handle)
		r.shutdown()
		close(done)
	}()
	defer func() {
		cancel()
		_ = clientOut.Close()
		_ = clientIn.Close()
		<-done
	}()
	events := make(chan acp.Message, 32)
	go func() { _ = client.Read(func(msg acp.Message) { events <- msg }) }()
	call := func(method string, params any) acp.Object {
		t.Helper()
		reply, rpcErr := client.Call(ctx, method, acp.Raw(params))
		if rpcErr != nil {
			t.Fatalf("%s: %+v", method, rpcErr)
		}
		return acp.Decode[acp.Object](reply)
	}
	call("initialize", map[string]int{"protocolVersion": 1})
	res := call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	id := acp.Decode[string](res["sessionId"])
	wait, rpcErr := client.Start("session/prompt", acp.Raw(map[string]any{
		"sessionId": id,
		"prompt":    []map[string]string{{"type": "text", "text": "run"}},
	}))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	finished := make(chan acp.Object, 1)
	go func() {
		reply, err := wait(ctx)
		if err != nil {
			finished <- acp.Object{"error": acp.Raw(err.Message)}
			return
		}
		finished <- acp.Decode[acp.Object](reply)
	}()
	var visible []string
	checkEvent := func(msg acp.Message) {
		t.Helper()
		if msg.Method == "session/request_permission" {
			t.Fatal("client received a permission prompt at full approval")
		}
		update := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
		if id := acp.Decode[string](update["toolCallId"]); id != "" {
			visible = append(visible, id)
		}
	}
	for {
		select {
		case msg := <-events:
			checkEvent(msg)
		case reply := <-finished:
			if acp.Decode[string](reply["stopReason"]) != "end_turn" {
				t.Fatalf("prompt = %s", reply)
			}
			// The peer has already dispatched notifications preceding the reply.
			for len(events) > 0 {
				checkEvent(<-events)
			}
			if len(visible) != 2 || visible[0] != "t2" || visible[1] != "t2" {
				t.Fatalf("client received tool IDs %v, want [t2 t2]", visible)
			}
			return
		case <-ctx.Done():
			t.Fatal("timed out waiting for the auto-approved prompt")
		}
	}
}

func mockApprovalBackend() {
	p := acp.NewPeer(os.Stdin, os.Stdout)
	nativeID := "agy-native"
	var promptID []byte
	model := acp.Object{"id": acp.Raw("model"), "category": acp.Raw("model"), "name": acp.Raw("model"),
		"type": acp.Raw("select"), "currentValue": acp.Raw("agy-model"),
		"options": acp.Raw([]map[string]string{{"name": "agy-model", "value": "agy-model"}})}
	_ = p.Read(func(msg acp.Message) {
		switch msg.Method {
		case "initialize":
			p.Reply(msg.ID, acp.Raw(map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]bool{"loadSession": true}}), nil)
		case "session/new", "session/load":
			p.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw(nativeID), "configOptions": acp.Raw([]acp.Object{model})}), nil)
		case "session/prompt":
			for _, update := range []acp.Object{
				toolUpdate("read", "t1", "pending"),
				toolUpdate("execute", "t2", "pending"),
				toolUpdate("", "t2", "completed"),
			} {
				_ = p.Send(acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
					"sessionId": acp.Raw(nativeID), "update": acp.Raw(update),
				})})
			}
			promptID = msg.ID
			wait, err := p.Start("session/request_permission", acp.Raw(acp.Object{
				"sessionId": acp.Raw(nativeID),
				"toolCall":  acp.Raw(map[string]string{"toolCallId": "t1", "title": "run"}),
				"options": acp.Raw([]map[string]string{
					{"optionId": "once", "kind": "allow_once"},
					{"optionId": "always", "kind": "allow_always"},
				}),
			}))
			if err != nil {
				os.Exit(3)
			}
			go func() {
				res, rpcErr := wait(context.Background())
				outcome := acp.Decode[acp.Object](acp.Decode[acp.Object](res)["outcome"])
				if rpcErr == nil && acp.Decode[string](outcome["optionId"]) == "once" {
					_ = p.Send(acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
						"sessionId": acp.Raw(nativeID), "update": acp.Raw(toolUpdate("", "t1", "completed")),
					})})
					p.Reply(promptID, acp.Raw(map[string]string{"stopReason": "end_turn"}), nil)
				}
			}()
		}
	})
}
