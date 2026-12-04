package session

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/pool"
)

func TestDeferredOptionUnifiedCrossBackend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cwd, store := t.TempDir(), Store(t.TempDir())

	var mu sync.Mutex
	turn1Entered := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	var eventsLog []string
	var definitions []backend.Definition
	var pools []*pool.Pool

	for _, name := range []string{"codex", "cursor"} {
		def := backend.Definition{ID: name, Name: name, Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
			peer := acp.NewPeer(in, out)
			currentModel := "default"
			currentThought := "medium"
			return peer.Read(func(msg acp.Message) {
				params := acp.Decode[acp.Object](msg.Params)
				id := acp.Decode[string](params["sessionId"])
				buildOpts := func() json.RawMessage {
					opts := []acp.Object{{
						"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
						"currentValue": acp.Raw(currentModel),
						"options":      acp.Raw([]map[string]string{{"value": "default", "name": "Default"}, {"value": "fast", "name": "Fast"}}),
					}}
					if name == "codex" {
						opts = append(opts, acp.Object{
							"id": acp.Raw("thought_level"), "category": acp.Raw("thought_level"), "type": acp.Raw("select"),
							"currentValue": acp.Raw(currentThought),
							"options":      acp.Raw([]map[string]string{{"value": "low", "name": "Low"}, {"value": "medium", "name": "Medium"}, {"value": "high", "name": "High"}}),
						})
					}
					return acp.Raw(opts)
				}
				switch msg.Method {
				case "initialize":
					peer.Reply(msg.ID, acp.Raw(acp.Object{"protocolVersion": acp.Raw(1), "agentCapabilities": acp.Raw(map[string]bool{"loadSession": true})}), nil)
				case "session/new":
					peer.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw(name + "-native"), "configOptions": buildOpts()}), nil)
				case "session/set_config_option":
					cfgID := acp.Decode[string](params["configId"])
					val := acp.Decode[string](params["value"])
					mu.Lock()
					eventsLog = append(eventsLog, name+":set:"+cfgID+"="+val)
					mu.Unlock()
					if cfgID == "model" {
						currentModel = val
					} else if cfgID == "thought_level" {
						currentThought = val
					}
					peer.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": buildOpts()}), nil)
				case "session/prompt":
					blocks := acp.Decode[[]acp.Object](params["prompt"])
					text := acp.Decode[string](blocks[len(blocks)-1]["text"])
					if name == "codex" && strings.Contains(text, "turn-one") {
						mu.Lock()
						eventsLog = append(eventsLog, "codex:prompt-start")
						mu.Unlock()
						close(turn1Entered)
						<-releaseTurn1
						mu.Lock()
						eventsLog = append(eventsLog, "codex:prompt-end:"+currentModel+":"+currentThought)
						mu.Unlock()
					} else {
						mu.Lock()
						eventsLog = append(eventsLog, name+":prompt:"+currentModel+":"+text)
						mu.Unlock()
					}
					_ = peer.Send(acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
						"sessionId": acp.Raw(id),
						"update":    acp.Raw(acp.Object{"sessionUpdate": acp.Raw("agent_message_chunk"), "content": acp.Raw(map[string]string{"type": "text", "text": "reply-from-" + name})}),
					})})
					peer.Reply(msg.ID, acp.Raw(acp.Object{"stopReason": acp.Raw("end_turn")}), nil)
				}
			})
		}}
		instance := pool.New(ctx, def, cwd)
		pools = append(pools, instance)
		definitions = append(definitions, instance.Definition())
	}
	defer func() {
		cancel()
		for _, instance := range pools {
			instance.Wait()
		}
	}()

	in, out := net.Pipe()
	deadline, _ := ctx.Deadline()
	_ = in.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer out.Close()
		_ = Serve(ctx, out, out, definitions, "codex", store, Options{
			KeepBackendsWarm: true,
			ModelCatalog: func(id string) json.RawMessage {
				return acp.Raw([]acp.Object{{
					"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
					"currentValue": acp.Raw("default"),
					"options":      acp.Raw([]map[string]string{{"value": "default", "name": "Default"}, {"value": "fast", "name": "Fast"}}),
				}})
			},
		})
	}()
	client := acp.NewPeer(in, in)
	updates := make(chan acp.Message, 32)
	go func() { _ = client.Read(func(msg acp.Message) { updates <- msg }) }()
	defer func() {
		_ = in.Close()
		<-done
	}()

	call := func(method string, params any) acp.Object {
		t.Helper()
		res, err := client.Call(ctx, method, acp.Raw(params))
		if err != nil {
			t.Fatalf("%s: %+v", method, err)
		}
		return acp.Decode[acp.Object](res)
	}
	call("initialize", map[string]int{"protocolVersion": 1})
	sid := acp.Decode[string](call("session/new", map[string]string{"cwd": cwd})["sessionId"])

	waitTurn1, rpcErr := client.Start("session/prompt", acp.Raw(map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]string{{"type": "text", "text": "turn-one"}},
	}))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	<-turn1Entered

	// Another concurrent prompt must still fail with session is busy.
	if _, busyErr := client.Call(ctx, "session/prompt", acp.Raw(map[string]any{
		"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "concurrent"}},
	})); busyErr == nil || busyErr.Message != "session is busy" {
		t.Fatalf("expected session is busy for concurrent prompt, got %+v", busyErr)
	}

	// Unknown model must still fail immediately while busy.
	if _, badErr := client.Call(ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": sid, "configId": unifiedModelConfig, "value": "unknown/x",
	})); badErr == nil || badErr.Code != -32602 {
		t.Fatalf("expected invalid params for unknown model, got %+v", badErr)
	}

	// Queue multiple changes while busy; latest per option wins.
	call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "low"})
	resThought := call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "high"})
	resModel := call("session/set_model", map[string]string{"sessionId": sid, "modelId": "cursor/fast"})

	opts := acp.Decode[[]acp.Object](resModel["configOptions"])
	if acp.Decode[string](opts[0]["currentValue"]) != "cursor/fast" || acp.Decode[string](opts[1]["currentValue"]) != "high" {
		t.Fatalf("expected optimistic configOptions, got model=%s thought=%s", resModel["configOptions"], resThought["configOptions"])
	}

	// Current turn must not have been changed yet.
	mu.Lock()
	if len(eventsLog) != 1 || eventsLog[0] != "codex:prompt-start" {
		t.Fatalf("unexpected backend calls while turn 1 is active: %v", eventsLog)
	}
	mu.Unlock()

	close(releaseTurn1)
	reply1, err1 := waitTurn1(ctx)
	if err1 != nil || acp.Decode[string](acp.Decode[acp.Object](reply1)["stopReason"]) != "end_turn" {
		t.Fatalf("turn 1 failed: %s %+v", reply1, err1)
	}

	// Wait for config_option_update reflecting cursor's real options after turn 1.
	var sawConfigUpdate bool
	for !sawConfigUpdate {
		select {
		case msg := <-updates:
			u := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
			if acp.Decode[string](u["sessionUpdate"]) == "config_option_update" {
				cfg := acp.Decode[[]acp.Object](u["configOptions"])
				if len(cfg) == 1 && acp.Decode[string](cfg[0]["currentValue"]) == "cursor/fast" {
					sawConfigUpdate = true
				}
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for config_option_update after turn 1")
		}
	}

	// Next prompt runs on cursor/fast without needing any extra call.
	call("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]string{{"type": "text", "text": "turn-two"}},
	})

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"codex:prompt-start",
		"codex:prompt-end:default:medium",
		"codex:set:thought_level=high",
		"cursor:set:model=fast",
		"cursor:prompt:fast:turn-two",
	}
	if !slices.Equal(eventsLog, want) {
		t.Fatalf("eventsLog = %v, want %v", eventsLog, want)
	}
}

func TestDeferredOptionStdioCancelledTurnAndFailureRevert(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cwd, store := t.TempDir(), Store(t.TempDir())

	var mu sync.Mutex
	turn1Entered := make(chan struct{})
	turn3Entered := make(chan struct{})
	releaseTurn3 := make(chan struct{})
	var eventsLog []string
	var promptID []byte

	def := backend.Definition{ID: "claude", Name: "Claude", Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
		peer := acp.NewPeer(in, out)
		thought := "medium"
		mode := "default"
		return peer.Read(func(msg acp.Message) {
			params := acp.Decode[acp.Object](msg.Params)
			buildOpts := func() json.RawMessage {
				return acp.Raw([]acp.Object{
					{"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"), "currentValue": acp.Raw("sonnet"), "options": acp.Raw([]map[string]string{{"value": "sonnet", "name": "Sonnet"}})},
					{"id": acp.Raw("thought_level"), "category": acp.Raw("thought_level"), "type": acp.Raw("select"), "currentValue": acp.Raw(thought), "options": acp.Raw([]map[string]string{{"value": "medium", "name": "Medium"}, {"value": "high", "name": "High"}})},
					{"id": acp.Raw("mode"), "category": acp.Raw("mode"), "type": acp.Raw("select"), "currentValue": acp.Raw(mode), "options": acp.Raw([]map[string]string{{"value": "default", "name": "Default"}, {"value": "plan", "name": "Plan"}})},
				})
			}
			switch msg.Method {
			case "initialize":
				peer.Reply(msg.ID, acp.Raw(acp.Object{"protocolVersion": acp.Raw(1)}), nil)
			case "session/new":
				peer.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw("claude-native"), "configOptions": buildOpts()}), nil)
			case "session/set_config_option":
				cfgID := acp.Decode[string](params["configId"])
				val := acp.Decode[string](params["value"])
				if val == "invalid" {
					peer.Reply(msg.ID, nil, acp.Failure(-32602, "invalid value"))
					return
				}
				mu.Lock()
				eventsLog = append(eventsLog, "set_config:"+cfgID+"="+val)
				mu.Unlock()
				if cfgID == "thought_level" {
					thought = val
				}
				peer.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": buildOpts()}), nil)
			case "session/set_mode":
				mode = acp.Decode[string](params["modeId"])
				mu.Lock()
				eventsLog = append(eventsLog, "set_mode:"+mode)
				mu.Unlock()
				peer.Reply(msg.ID, acp.Raw(acp.Object{}), nil)
			case "session/prompt":
				text := acp.Decode[string](acp.Decode[[]acp.Object](params["prompt"])[0]["text"])
				if text == "turn-one" {
					promptID = msg.ID
					close(turn1Entered)
					return
				}
				if text == "turn-three" {
					close(turn3Entered)
					<-releaseTurn3
				}
				mu.Lock()
				eventsLog = append(eventsLog, "prompt:"+thought+":"+mode+":"+text)
				mu.Unlock()
				peer.Reply(msg.ID, acp.Raw(acp.Object{"stopReason": acp.Raw("end_turn")}), nil)
			case "session/cancel":
				mu.Lock()
				eventsLog = append(eventsLog, "cancelled:"+thought+":"+mode)
				mu.Unlock()
				peer.Reply(promptID, acp.Raw(acp.Object{"stopReason": acp.Raw("cancelled")}), nil)
			}
		})
	}}

	in, out := net.Pipe()
	deadline, _ := ctx.Deadline()
	_ = in.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer out.Close()
		_ = Serve(ctx, out, out, []backend.Definition{def, {ID: "codex", Name: "Codex"}}, "claude", store, Options{})
	}()
	client := acp.NewPeer(in, in)
	updates := make(chan acp.Message, 32)
	go func() { _ = client.Read(func(msg acp.Message) { updates <- msg }) }()
	defer func() {
		_ = in.Close()
		<-done
	}()

	call := func(method string, params any) acp.Object {
		t.Helper()
		res, err := client.Call(ctx, method, acp.Raw(params))
		if err != nil {
			t.Fatalf("%s: %+v", method, err)
		}
		return acp.Decode[acp.Object](res)
	}
	call("initialize", map[string]int{"protocolVersion": 1})
	sid := acp.Decode[string](call("session/new", map[string]string{"cwd": cwd})["sessionId"])

	waitTurn1, rpcErr := client.Start("session/prompt", acp.Raw(map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]string{{"type": "text", "text": "turn-one"}},
	}))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	<-turn1Entered

	// Switching backend after prompt started in stdio mode is still rejected.
	if _, err := client.Call(ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": sid, "configId": backendConfig, "value": "codex",
	})); err == nil || !strings.Contains(err.Message, "backend is locked") {
		t.Fatalf("expected backend locked error, got %+v", err)
	}

	// Unprefixed/wrong-prefixed model in stdio mode is still rejected.
	if _, err := client.Call(ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": sid, "configId": "model", "value": "wrong/sonnet",
	})); err == nil || !strings.Contains(err.Message, "expected a model ID prefixed by claude/") {
		t.Fatalf("expected prefix error, got %+v", err)
	}

	// Valid native options and set_mode succeed immediately while busy.
	call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "high"})
	call("session/set_mode", map[string]string{"sessionId": sid, "modeId": "plan"})

	// Cancel turn 1; deferred options still apply for turn 2.
	if err := client.Send(acp.Message{Method: "session/cancel", Params: acp.Raw(map[string]string{"sessionId": sid})}); err != nil {
		t.Fatal(err)
	}
	reply1, err1 := waitTurn1(ctx)
	if err1 != nil || acp.Decode[string](acp.Decode[acp.Object](reply1)["stopReason"]) != "cancelled" {
		t.Fatalf("cancel result %s, err %+v", reply1, err1)
	}

	waitConfigUpdate := func(wantThought string) {
		t.Helper()
		for {
			select {
			case msg := <-updates:
				u := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
				if acp.Decode[string](u["sessionUpdate"]) == "config_option_update" {
					for _, opt := range acp.Decode[[]acp.Object](u["configOptions"]) {
						if acp.Decode[string](opt["id"]) == "thought_level" && acp.Decode[string](opt["currentValue"]) == wantThought {
							return
						}
					}
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for config_option_update with thought_level=%s", wantThought)
			}
		}
	}
	waitConfigUpdate("high")

	call("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]string{{"type": "text", "text": "turn-two"}},
	})

	// If a deferred option is rejected by the backend on apply, config_option_update reverts it.
	waitTurn3, rpcErr := client.Start("session/prompt", acp.Raw(map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]string{{"type": "text", "text": "turn-three"}},
	}))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	<-turn3Entered
	resInvalid := call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "invalid"})
	var gotThought string
	for _, opt := range acp.Decode[[]acp.Object](resInvalid["configOptions"]) {
		if acp.Decode[string](opt["id"]) == "thought_level" {
			gotThought = acp.Decode[string](opt["currentValue"])
		}
	}
	if gotThought != "invalid" {
		t.Fatalf("expected optimistic value, got %s", resInvalid["configOptions"])
	}
	close(releaseTurn3)
	if _, err := waitTurn3(ctx); err != nil {
		t.Fatalf("turn 3 failed: %+v", err)
	}
	waitConfigUpdate("high")

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"cancelled:medium:default",
		"set_config:thought_level=high",
		"set_mode:plan",
		"prompt:high:plan:turn-two",
		"prompt:high:plan:turn-three",
	}
	if !slices.Equal(eventsLog, want) {
		t.Fatalf("eventsLog = %v, want %v", eventsLog, want)
	}
}
