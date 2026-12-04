package session

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

func TestRouterACP(t *testing.T) {
	if name := os.Getenv("ACPCLI_TEST_HELPER"); name != "" {
		mockBackend(os.Args[len(os.Args)-1])
		os.Exit(0)
	}
	cwd := t.TempDir()
	alias := filepath.Join(t.TempDir(), "workspace-alias")
	if err := os.Symlink(cwd, alias); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cwd, ".claude", "skills", "review")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("---\ndescription: Review changes\nargument-hint: path\n---\nReview $ARGUMENTS."), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACPCLI_TEST_HELPER", "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	routerIn, clientOut := io.Pipe()
	clientIn, routerOut := io.Pipe()
	client := acp.NewPeer(clientIn, clientOut)
	list := []backend.Definition{
		{ID: "claude", Name: "Claude Code", Command: []string{executable, "-test.run=^TestRouterACP$", "--", "claude"}},
		{ID: "codex", Name: "Codex", Command: []string{executable, "-test.run=^TestRouterACP$", "--", "codex"}},
	}
	r := &router{ctx: ctx, front: acp.NewPeer(routerIn, routerOut), backends: list, defaultBackend: &list[0], store: Store(t.TempDir()), sessions: make(map[string]*session)}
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
	go func() {
		_ = client.Read(func(msg acp.Message) { events <- msg })
	}()
	call := func(method string, params any) acp.Object {
		t.Helper()
		reply, rpcErr := client.Call(ctx, method, acp.Raw(params))
		if rpcErr != nil {
			t.Fatalf("%s: %+v", method, rpcErr)
		}
		return acp.Decode[acp.Object](reply)
	}
	hello := call("initialize", map[string]int{"protocolVersion": 1})
	prompt := acp.Decode[acp.Object](acp.Decode[acp.Object](hello["agentCapabilities"])["promptCapabilities"])
	if !acp.Decode[bool](prompt["image"]) {
		t.Fatalf("image input is not advertised: %s", hello["agentCapabilities"])
	}
	for _, backend := range list {
		res := call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
		id := acp.Decode[string](res["sessionId"])
		if backend.ID == "codex" {
			res = call("session/set_config_option", map[string]any{
				"sessionId": id, "configId": backendConfig, "value": backend.ID,
			})
		}
		options := acp.Decode[[]acp.Object](res["configOptions"])
		if id == "" || len(options) != 2 || acp.Decode[string](options[1]["currentValue"]) != backend.ID+"/"+backend.ID+"-model" {
			t.Fatalf("wrong session or options: %s, %s", id, res["configOptions"])
		}
		res = call("session/set_config_option", map[string]string{
			"sessionId": id, "configId": "model", "value": backend.ID + "/" + backend.ID + "-model",
		})
		if len(acp.Decode[[]acp.Object](res["configOptions"])) != 3 {
			t.Fatalf("reasoning options did not refresh: %s", res["configOptions"])
		}
		wait, rpcErr := client.Start("session/prompt", acp.Raw(map[string]any{
			"sessionId": id,
			"prompt":    []map[string]string{{"type": "text", "text": "/review router.go"}},
		}))
		if rpcErr != nil {
			t.Fatal(rpcErr)
		}
		var sawCommand, sawChunk bool
	approval:
		for {
			select {
			case msg := <-events:
				p := acp.Decode[acp.Object](msg.Params)
				if acp.Decode[string](p["sessionId"]) != id {
					continue
				}
				if msg.Method == "session/request_permission" {
					client.Reply(msg.ID, acp.Raw(map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": "deny"}}), nil)
					break approval
				}
				update := acp.Decode[acp.Object](p["update"])
				switch acp.Decode[string](update["sessionUpdate"]) {
				case "available_commands_update":
					sawCommand = strings.Contains(string(update["availableCommands"]), `"review"`)
				case "agent_message_chunk":
					sawChunk = strings.Contains(string(update["content"]), "Review router.go.")
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for approval")
			}
		}
		if !sawCommand || !sawChunk {
			t.Fatalf("command published = %t, expanded prompt streamed = %t", sawCommand, sawChunk)
		}
		if err := client.Send(acp.Message{Method: "session/cancel", Params: acp.Raw(map[string]string{"sessionId": id})}); err != nil {
			t.Fatal(err)
		}
		reply, rpcErr := wait(ctx)
		if rpcErr != nil || acp.Decode[string](acp.Decode[acp.Object](reply)["stopReason"]) != "cancelled" {
			t.Fatalf("cancel result %s, error %+v", reply, rpcErr)
		}
		call("session/close", map[string]string{"sessionId": id})
		listed := call("session/list", map[string]string{"cwd": alias})
		if !strings.Contains(string(listed["sessions"]), id) {
			t.Fatalf("session missing when listing through workspace alias: %s", listed["sessions"])
		}
		_, loadErr := client.Call(ctx, "session/load", acp.Raw(map[string]string{"sessionId": id, "cwd": filepath.Dir(alias)}))
		if loadErr == nil || loadErr.Code != -32602 {
			t.Fatalf("load through a different workspace returned error %v", loadErr)
		}
		restored := call("session/load", map[string]any{"sessionId": id, "cwd": alias, "mcpServers": []any{}})
		configs := acp.Decode[[]acp.Object](restored["configOptions"])
		if len(configs) != 2 || acp.Decode[string](configs[1]["currentValue"]) != backend.ID+"/"+backend.ID+"-model" {
			t.Fatalf("load returned wrong backend: %s", restored["configOptions"])
		}
		for replayed := false; !replayed; {
			select {
			case event := <-events:
				params := acp.Decode[acp.Object](event.Params)
				if strings.Contains(string(params["update"]), "restored history") {
					if acp.Decode[string](params["sessionId"]) != id {
						t.Fatalf("replay used wrong session ID: %s", event.Params)
					}
					replayed = true
				}
			case <-ctx.Done():
				t.Fatal("load did not replay history")
			}
		}
		call("session/close", map[string]string{"sessionId": id})
	}
}

func mockBackend(name string) {
	p := acp.NewPeer(os.Stdin, os.Stdout)
	nativeID := name + "-native"
	var promptID []byte
	config := func(category, value string) acp.Object {
		return acp.Object{"id": acp.Raw(category), "category": acp.Raw(category), "name": acp.Raw(category),
			"type": acp.Raw("select"), "currentValue": acp.Raw(value),
			"options": acp.Raw([]map[string]string{{"name": value, "value": value}})}
	}
	model := config("model", name+"-model")
	denial := make(chan bool, 1)
	_ = p.Read(func(msg acp.Message) {
		params := acp.Decode[acp.Object](msg.Params)
		if id := acp.Decode[string](params["sessionId"]); id != "" && id != nativeID {
			os.Exit(2)
		}
		switch msg.Method {
		case "initialize":
			p.Reply(msg.ID, acp.Raw(map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]bool{"loadSession": true}}), nil)
		case "session/new":
			p.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw(nativeID), "configOptions": acp.Raw([]acp.Object{model})}), nil)
		case "session/load":
			_ = p.Send(acp.Message{Method: "session/update", Params: acp.Raw(map[string]any{
				"sessionId": nativeID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": "restored history"}},
			})})
			p.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": acp.Raw([]acp.Object{model})}), nil)
		case "session/set_config_option":
			p.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": acp.Raw([]acp.Object{model, config("thought_level", "high")})}), nil)
		case "session/prompt":
			promptID = msg.ID
			prompt := acp.Decode[[]acp.Object](params["prompt"])
			_ = p.Send(acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
				"sessionId": acp.Raw(nativeID),
				"update":    acp.Raw(acp.Object{"sessionUpdate": acp.Raw("agent_message_chunk"), "content": acp.Raw(prompt[0])}),
			})})
			wait, err := p.Start("session/request_permission", acp.Raw(acp.Object{"sessionId": acp.Raw(nativeID),
				"toolCall": acp.Raw(map[string]string{"toolCallId": "review", "title": "Review"}),
				"options":  acp.Raw([]map[string]string{{"optionId": "deny", "name": "Reject", "kind": "reject_once"}}),
			}))
			if err != nil {
				os.Exit(3)
			}
			go func() {
				res, rpcErr := wait(context.Background())
				outcome := acp.Decode[acp.Object](acp.Decode[acp.Object](res)["outcome"])
				denial <- rpcErr == nil && acp.Decode[string](outcome["optionId"]) == "deny"
			}()
		case "session/cancel":
			go func() {
				if <-denial {
					p.Reply(promptID, acp.Raw(map[string]string{"stopReason": "cancelled"}), nil)
				}
			}()
		}
	})
}
