package session_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/pool"
	"github.com/jiamadi/acpcli/internal/review"
	"github.com/jiamadi/acpcli/internal/session"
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

	done := make(chan struct{})
	go func() {
		_ = session.Serve(ctx, routerIn, routerOut, list, list[0].ID, session.Store(t.TempDir()), session.Options{HideTools: []string{"read"}})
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
			// The peer dispatches notifications before sending its reply, so pre-reply updates must be visible here.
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

func toolUpdate(kind, id, status string) acp.Object {
	update := acp.Object{"sessionUpdate": acp.Raw("tool_call_update"), "toolCallId": acp.Raw(id)}
	if kind != "" {
		update["sessionUpdate"] = acp.Raw("tool_call")
		update["kind"] = acp.Raw(kind)
	}
	if status != "" {
		update["status"] = acp.Raw(status)
	}
	return update
}

func TestBackendHistoryAcrossReconnect(t *testing.T) {
	for _, mode := range []string{"reference", "archive"} {
		t.Run(mode, func(t *testing.T) {
			testBackendHistory(t, mode == "archive")
		})
	}
}

func testBackendHistory(t *testing.T, archive bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cwd, store := t.TempDir(), session.Store(t.TempDir())
	var mu sync.Mutex
	nativeHistory := make(map[string][]acp.Object)
	var offline bool
	var definitions []backend.Definition
	var pools []*pool.Pool
	for _, name := range []string{"codex", "cursor"} {
		model := acp.Raw([]acp.Object{{
			"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
			"currentValue": acp.Raw("default"),
			"options":      acp.Raw([]map[string]string{{"value": "default", "name": "Default"}}),
		}})
		definition := backend.Definition{ID: name, Name: name, Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
			peer := acp.NewPeer(in, out)
			return peer.Read(func(msg acp.Message) {
				mu.Lock()
				defer mu.Unlock()
				params := acp.Decode[acp.Object](msg.Params)
				id := acp.Decode[string](params["sessionId"])
				result := acp.Object{"configOptions": model}
				switch msg.Method {
				case "initialize":
					result = acp.Object{"protocolVersion": acp.Raw(1), "agentCapabilities": acp.Raw(map[string]bool{"loadSession": true})}
				case "session/new":
					id = name + "-native"
					if _, exists := nativeHistory[id]; exists {
						peer.Reply(msg.ID, nil, acp.Failure(-32603, "native session was recreated"))
						return
					}
					nativeHistory[id] = nil
					result["sessionId"] = acp.Raw(id)
				case "session/load":
					events, exists := nativeHistory[id]
					if offline || !exists || id != name+"-native" {
						peer.Reply(msg.ID, nil, acp.Failure(-32603, "native history unavailable"))
						return
					}
					for _, event := range events {
						sendHistoryTestEvent(peer, id, event)
					}
					if len(events) != 0 {
						content := acp.Decode[acp.Object](events[0]["content"])
						marker := acp.Decode[string](content["text"])
						sendHistoryTestTitle(peer, id, marker)
					}
				case "session/prompt":
					blocks := acp.Decode[[]acp.Object](params["prompt"])
					if id != name+"-native" || len(blocks) != 2 {
						peer.Reply(msg.ID, nil, acp.Failure(-32603, "wrong native ID or prompt"))
						return
					}
					question := acp.Decode[string](blocks[1]["text"])
					context := acp.Decode[string](blocks[0]["text"])
					firstPrompt := len(nativeHistory[id]) == 0
					for _, previous := range []string{"one", "two", "three"} {
						want := question == "question-two" && previous == "one" ||
							question == "question-three" && previous == "two" ||
							question == "question-four" && previous == "three"
						if strings.Contains(context, "question-"+previous) != want {
							peer.Reply(msg.ID, nil, acp.Failure(-32603, "incorrect handoff for "+question+": "+context))
							return
						}
					}
					for _, block := range blocks {
						nativeHistory[id] = append(nativeHistory[id], acp.Object{
							"sessionUpdate": acp.Raw("user_message_chunk"), "content": acp.Raw(block),
						})
					}
					answer := acp.Object{
						"sessionUpdate": acp.Raw("agent_message_chunk"),
						"content":       acp.Raw(map[string]string{"type": "text", "text": "answer-" + strings.TrimPrefix(question, "question-")}),
					}
					nativeHistory[id] = append(nativeHistory[id], answer)
					sendHistoryTestEvent(peer, id, answer)
					if firstPrompt {
						sendHistoryTestTitle(peer, id, context)
					}
					result = acp.Object{"stopReason": acp.Raw("end_turn")}
				}
				peer.Reply(msg.ID, acp.Raw(result), nil)
			})
		}}
		instance := pool.New(ctx, definition, cwd)
		pools = append(pools, instance)
		definitions = append(definitions, instance.Definition())
	}
	defer func() {
		cancel()
		for _, instance := range pools {
			instance.Wait()
		}
	}()

	connect := func() (*acp.Peer, chan acp.Message, func()) {
		in, out := net.Pipe()
		deadline, _ := ctx.Deadline()
		_ = in.SetDeadline(deadline)
		events := make(chan acp.Message, 64)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer out.Close()
			_ = session.Serve(ctx, out, out, definitions, "codex", store, session.Options{
				Archive: archive, KeepBackendsWarm: true, ModelCatalog: func(string) json.RawMessage { return nil },
			})
		}()
		peer := acp.NewPeer(in, in)
		go func() { _ = peer.Read(func(event acp.Message) { events <- event }) }()
		return peer, events, func() {
			_ = in.Close()
			<-done
		}
	}
	peer, liveEvents, closeFirst := connect()
	defer closeFirst()
	call := func(method string, params any) acp.Object {
		t.Helper()
		result, err := peer.Call(ctx, method, acp.Raw(params))
		if err != nil {
			t.Fatalf("%s: %+v", method, err)
		}
		return acp.Decode[acp.Object](result)
	}
	init := map[string]int{"protocolVersion": 1}
	call("initialize", init)
	id := acp.Decode[string](call("session/new", map[string]string{"cwd": cwd})["sessionId"])
	selectModel := func(name string) {
		call("session/set_model", map[string]string{"sessionId": id, "modelId": name + "/default"})
	}
	prompt := func(question string) {
		call("session/prompt", map[string]any{
			"sessionId": id, "prompt": []map[string]string{{"type": "text", "text": "question-" + question}},
		})
	}
	prompt("one")
	assertHistoryTestTitle(t, ctx, liveEvents, "question-one")
	selectModel("cursor")
	prompt("two")
	selectModel("codex")
	prompt("three")
	closeFirst()

	records, err := store.List()
	if err != nil || len(records) != 1 {
		t.Fatalf("list persisted sessions: %+v, %v", records, err)
	}
	record := records[0]
	if record.ID != id || record.Backend != "codex" || record.NativeID != "codex-native" {
		t.Fatalf("unexpected persisted session binding: %+v", record)
	}

	data, err := os.ReadFile(filepath.Join(string(store), id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "answer-two") != archive {
		t.Fatalf("incorrect storage for archive=%t", archive)
	}
	reopen := func() (chan acp.Message, func()) {
		var updates chan acp.Message
		var closeConn func()
		peer, updates, closeConn = connect()
		call("initialize", init)
		call("session/load", map[string]string{"sessionId": id, "cwd": cwd})
		return updates, closeConn
	}
	events, closeSecond := reopen()
	defer closeSecond()
	var replay []string
	for len(events) > 0 && len(replay) < 6 {
		event := <-events
		update := acp.Decode[acp.Object](acp.Decode[acp.Object](event.Params)["update"])
		if update == nil {
			continue
		}
		text := acp.Decode[string](acp.Decode[acp.Object](update["content"])["text"])
		replay = append(replay, text)
	}
	if strings.Join(replay, ",") != "question-one,answer-one,question-two,answer-two,question-three,answer-three" {
		t.Fatalf("replay = %q", replay)
	}
	assertHistoryTestTitle(t, ctx, events, "question-one")
	selectModel("cursor")
	prompt("four")
	closeSecond()
	if archive {
		mu.Lock()
		offline = true
		mu.Unlock()
		events, closeOffline := reopen()
		defer closeOffline()
		var found bool
		for len(events) > 0 {
			found = found || strings.Contains(string((<-events).Params), "answer-four")
			if found {
				break
			}
		}
		if !found {
			t.Fatal("archive did not replay while the native backend was offline")
		}
	}
}

func assertHistoryTestTitle(t *testing.T, ctx context.Context, events <-chan acp.Message, want string) {
	t.Helper()
	for {
		select {
		case msg := <-events:
			update := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
			if acp.Decode[string](update["sessionUpdate"]) == "session_info_update" {
				if got := acp.Decode[string](update["title"]); got != want {
					t.Fatalf("title = %q, want %q", got, want)
				}
				return
			}
		case <-ctx.Done():
			t.Fatalf("waiting for title %q: %v", want, ctx.Err())
		}
	}
}

func sendHistoryTestTitle(peer *acp.Peer, nativeID, markedPrompt string) {
	sendHistoryTestEvent(peer, nativeID, acp.Object{
		"sessionUpdate": acp.Raw("session_info_update"),
		"title":         acp.Raw(strings.Join(strings.Fields(markedPrompt), " ")),
	})
}

func sendHistoryTestEvent(peer *acp.Peer, nativeID string, event acp.Object) {
	_ = peer.Send(acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
		"sessionId": acp.Raw(nativeID), "update": acp.Raw(event),
	})})
}

func TestDeferredOptionUnifiedCrossBackend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cwd, store := t.TempDir(), session.Store(t.TempDir())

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
		_ = session.Serve(ctx, out, out, definitions, "codex", store, session.Options{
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

	// Sending another prompt while a turn is active must still fail with "session is busy".
	if _, busyErr := client.Call(ctx, "session/prompt", acp.Raw(map[string]any{
		"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "concurrent"}},
	})); busyErr == nil || busyErr.Message != "session is busy" {
		t.Fatalf("expected session is busy for concurrent prompt, got %+v", busyErr)
	}

	// Unknown models must still error immediately while busy instead of being deferred until turn end.
	if _, badErr := client.Call(ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": sid, "configId": "acpcli/model", "value": "unknown/x",
	})); badErr == nil || badErr.Code != -32602 {
		t.Fatalf("expected invalid params for unknown model, got %+v", badErr)
	}

	// Queue multiple option updates while busy; only the last value per option key should apply.
	call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "low"})
	resThought := call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "high"})
	resModel := call("session/set_model", map[string]string{"sessionId": sid, "modelId": "cursor/fast"})

	opts := acp.Decode[[]acp.Object](resModel["configOptions"])
	if acp.Decode[string](opts[0]["currentValue"]) != "cursor/fast" || acp.Decode[string](opts[1]["currentValue"]) != "high" {
		t.Fatalf("expected optimistic configOptions, got model=%s thought=%s", resModel["configOptions"], resThought["configOptions"])
	}

	// Queued options must not take effect yet; the active turn still runs with the previous configuration.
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

	// Wait for config_option_update reflecting cursor's real options after turn 1 completes.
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

	// The next prompt should run directly on cursor/fast without extra calls.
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
	cwd, store := t.TempDir(), session.Store(t.TempDir())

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
		_ = session.Serve(ctx, out, out, []backend.Definition{def, {ID: "codex", Name: "Codex"}}, "claude", store, session.Options{})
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

	// Switching backends after the first prompt must still be rejected in stdio mode.
	if _, err := client.Call(ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": sid, "configId": "acpcli/backend", "value": "codex",
	})); err == nil || !strings.Contains(err.Message, "backend is locked") {
		t.Fatalf("expected backend locked error, got %+v", err)
	}

	// Unprefixed or wrong-prefix model IDs must still be rejected in stdio mode.
	if _, err := client.Call(ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": sid, "configId": "model", "value": "wrong/sonnet",
	})); err == nil || !strings.Contains(err.Message, "expected a model ID prefixed by claude/") {
		t.Fatalf("expected prefix error, got %+v", err)
	}

	// Valid native config options and set_mode must still succeed immediately while busy.
	call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "thought_level", "value": "high"})
	call("session/set_mode", map[string]string{"sessionId": sid, "modeId": "plan"})

	// Cancel turn 1; queued options must still take effect for turn 2.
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

	// If a deferred option is rejected by the backend when applied, config_option_update should revert it.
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

	done := make(chan struct{})
	go func() {
		_ = session.Serve(ctx, routerIn, routerOut, list, list[0].ID, session.Store(t.TempDir()), session.Options{})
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
	if !acp.Decode[bool](prompt["image"]) || !acp.Decode[bool](prompt["embeddedContext"]) {
		t.Fatalf("prompt capabilities are not advertised: %s", hello["agentCapabilities"])
	}
	for _, backend := range list {
		res := call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
		id := acp.Decode[string](res["sessionId"])
		if backend.ID == "codex" {
			res = call("session/set_config_option", map[string]any{
				"sessionId": id, "configId": "acpcli/backend", "value": backend.ID,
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

func TestParseToolKinds(t *testing.T) {
	got, err := session.ParseToolKinds(" read, search ,,think")
	if err != nil || len(got) != 3 || got[2] != "think" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := session.ParseToolKinds(""); err != nil || len(got) != 0 {
		t.Fatalf("empty = %v, %v", got, err)
	}
	if _, err := session.ParseToolKinds("read,grep"); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestReviewSendsTextChangesToNativeClient(t *testing.T) {
	if err := review.Check(); err != nil {
		t.Skip(err)
	}
	cwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	routerIn, clientOut := io.Pipe()
	clientIn, routerOut := io.Pipe()
	client := acp.NewPeer(clientIn, clientOut)
	list := []backend.Definition{{
		ID: "test", Name: "Test", Approval: backend.Approval{Auto: true},
		Run: func(_ context.Context, mounted string, in io.Reader, out io.Writer) error {
			p := acp.NewPeer(in, out)
			return p.Read(func(msg acp.Message) {
				switch msg.Method {
				case "initialize":
					p.Reply(msg.ID, acp.Raw(map[string]int{"protocolVersion": 1}), nil)
				case "session/new":
					p.Reply(msg.ID, acp.Raw(map[string]string{"sessionId": "native"}), nil)
				case "session/prompt":
					if err := os.WriteFile(filepath.Join(mounted, "pending.txt"), []byte("review me"), 0600); err != nil {
						p.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
						return
					}
					p.Reply(msg.ID, acp.Raw(map[string]string{"stopReason": "end_turn"}), nil)
				}
			})
		},
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = session.Serve(ctx, routerIn, routerOut, list, list[0].ID, session.Store(t.TempDir()), session.Options{Review: true})
	}()
	defer func() {
		cancel()
		_ = clientOut.Close()
		_ = clientIn.Close()
		<-done
	}()
	requests := make(chan acp.Message, 4)
	go func() {
		_ = client.Read(func(msg acp.Message) {
			if msg.ID != nil {
				requests <- msg
			}
		})
	}()
	call := func(method string, params any) acp.Object {
		t.Helper()
		reply, err := client.Call(ctx, method, acp.Raw(params))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return acp.Decode[acp.Object](reply)
	}
	call("initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{"fs": map[string]bool{"writeTextFile": true}},
	})
	id := acp.Decode[string](call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})["sessionId"])
	wait, err := client.Start("session/prompt", acp.Raw(map[string]any{
		"sessionId": id, "prompt": []map[string]string{{"type": "text", "text": "edit"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-requests:
		params := acp.Decode[map[string]string](msg.Params)
		path := filepath.Join(cwd, "pending.txt")
		if msg.Method != "fs/write_text_file" || params["path"] != path ||
			params["content"] != "review me" || params["sessionId"] != id {
			t.Fatalf("unexpected native Review request: %s %s", msg.Method, msg.Params)
		}
		if err := os.WriteFile(path, []byte(params["content"]), 0600); err != nil {
			t.Fatal(err)
		}
		client.Reply(msg.ID, acp.Raw(map[string]string{}), nil)
	case <-ctx.Done():
		t.Fatal("Review did not send the changes to the client")
	}
	if _, err := wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedContextCapabilitiesAndFallback(t *testing.T) {
	cases := []struct {
		name            string
		backendID       string
		embeddedSupport bool
		wantTypes       []string
		wantFirstText   string
	}{
		{
			name:            "unsupported backend converts resource to text",
			backendID:       "cursor",
			embeddedSupport: false,
			wantTypes:       []string{"text", "text", "text", "image"},
			wantFirstText:   "[Context: zed:///agent/terminal-selection?lines=1]\nmake test",
		},
		{
			name:            "supported backend forwards resource verbatim",
			backendID:       "codex",
			embeddedSupport: true,
			wantTypes:       []string{"resource", "resource", "text", "image"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			routerIn, clientOut := io.Pipe()
			clientIn, routerOut := io.Pipe()
			client := acp.NewPeer(clientIn, clientOut)

			received := make(chan []acp.Object, 1)
			list := []backend.Definition{{
				ID: tc.backendID, Name: tc.backendID,
				Run: func(_ context.Context, _ string, r io.Reader, w io.Writer) error {
					p := acp.NewPeer(r, w)
					return p.Read(func(msg acp.Message) {
						switch msg.Method {
						case "initialize":
							p.Reply(msg.ID, acp.Raw(map[string]any{
								"protocolVersion": 1,
								"agentCapabilities": map[string]any{
									"promptCapabilities": map[string]bool{
										"image":           true,
										"embeddedContext": tc.embeddedSupport,
									},
								},
							}), nil)
						case "session/new":
							p.Reply(msg.ID, acp.Raw(map[string]any{"sessionId": "native-" + tc.backendID}), nil)
						case "session/prompt":
							params := acp.Decode[acp.Object](msg.Params)
							received <- acp.Decode[[]acp.Object](params["prompt"])
							p.Reply(msg.ID, acp.Raw(map[string]string{"stopReason": "end_turn"}), nil)
						}
					})
				},
			}}

			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = session.Serve(ctx, routerIn, routerOut, list, tc.backendID, session.Store(t.TempDir()), session.Options{})
			}()
			defer func() {
				cancel()
				_ = clientOut.Close()
				_ = clientIn.Close()
				<-done
			}()
			go func() { _ = client.Read(func(acp.Message) {}) }()

			call := func(method string, params any) acp.Object {
				t.Helper()
				reply, err := client.Call(ctx, method, acp.Raw(params))
				if err != nil {
					t.Fatalf("%s: %+v", method, err)
				}
				return acp.Decode[acp.Object](reply)
			}

			hello := call("initialize", map[string]int{"protocolVersion": 1})
			caps := acp.Decode[acp.Object](acp.Decode[acp.Object](hello["agentCapabilities"])["promptCapabilities"])
			if !acp.Decode[bool](caps["embeddedContext"]) {
				t.Fatalf("embeddedContext is not advertised: %s", hello["agentCapabilities"])
			}
			sid := acp.Decode[string](call("session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})["sessionId"])
			call("session/prompt", map[string]any{
				"sessionId": sid,
				"prompt": []any{
					map[string]any{
						"type": "resource",
						"resource": map[string]string{
							"uri":      "zed:///agent/terminal-selection?lines=1",
							"mimeType": "text/plain",
							"text":     "make test",
						},
					},
					map[string]any{
						"type": "resource",
						"resource": map[string]string{
							"uri":      "file:///tmp/blob.bin",
							"mimeType": "application/octet-stream",
							"blob":     "AAEC",
						},
					},
					map[string]any{"type": "text", "text": "explain this"},
					map[string]any{"type": "image", "mimeType": "image/png", "data": "AA=="},
				},
			})

			blocks := <-received
			if len(blocks) != len(tc.wantTypes) {
				t.Fatalf("received %d blocks, want %d: %v", len(blocks), len(tc.wantTypes), blocks)
			}
			for i, wantType := range tc.wantTypes {
				if got := acp.Decode[string](blocks[i]["type"]); got != wantType {
					t.Fatalf("block[%d].type = %q, want %q", i, got, wantType)
				}
			}
			if tc.wantFirstText != "" {
				if got := acp.Decode[string](blocks[0]["text"]); got != tc.wantFirstText {
					t.Fatalf("block[0].text = %q, want %q", got, tc.wantFirstText)
				}
				if got := acp.Decode[string](blocks[1]["text"]); got != "[Binary context: file:///tmp/blob.bin (application/octet-stream)]" {
					t.Fatalf("block[1].text = %q", got)
				}
			}
		})
	}
}

func TestSessionLoadReclaimsActiveSession(t *testing.T) {
	cases := []struct {
		name           string
		blockOldPrompt bool
	}{
		{name: "idle owner"},
		{name: "in-flight prompt owner", blockOldPrompt: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			cwd := t.TempDir()
			store := session.Store(t.TempDir())
			registry := &session.Registry{}

			var mu sync.Mutex
			promptCount := 0
			promptStarted := make(chan struct{}, 1)
			var blockOnce sync.Once

			list := []backend.Definition{{
				ID: "codex", Name: "Codex",
				Run: func(bctx context.Context, _ string, r io.Reader, w io.Writer) error {
					p := acp.NewPeer(r, w)
					return p.Read(func(msg acp.Message) {
						switch msg.Method {
						case "initialize":
							p.Reply(msg.ID, acp.Raw(map[string]any{
								"protocolVersion":   1,
								"agentCapabilities": map[string]bool{"loadSession": true},
							}), nil)
						case "session/new":
							p.Reply(msg.ID, acp.Raw(map[string]any{"sessionId": "codex-native"}), nil)
						case "session/load":
							p.Reply(msg.ID, acp.Raw(map[string]any{}), nil)
						case "session/prompt":
							mu.Lock()
							promptCount++
							count := promptCount
							mu.Unlock()
							if tc.blockOldPrompt && count == 1 {
								select {
								case promptStarted <- struct{}{}:
								default:
								}
								go blockOnce.Do(func() {
									<-bctx.Done()
								})
								return
							}
							p.Reply(msg.ID, acp.Raw(map[string]string{"stopReason": "end_turn"}), nil)
						}
					})
				},
			}}

			startClient := func() (*acp.Peer, func(string, any) (acp.Object, *acp.Error), func()) {
				routerIn, clientOut := io.Pipe()
				clientIn, routerOut := io.Pipe()
				client := acp.NewPeer(clientIn, clientOut)
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = session.Serve(ctx, routerIn, routerOut, list, "codex", store, session.Options{
						Archive:  true,
						Sessions: registry,
					})
				}()
				go func() { _ = client.Read(func(acp.Message) {}) }()
				call := func(method string, params any) (acp.Object, *acp.Error) {
					reply, err := client.Call(ctx, method, acp.Raw(params))
					if err != nil {
						return nil, err
					}
					return acp.Decode[acp.Object](reply), nil
				}
				if _, err := call("initialize", map[string]int{"protocolVersion": 1}); err != nil {
					t.Fatalf("initialize: %+v", err)
				}
				cleanup := func() {
					_ = clientOut.Close()
					_ = clientIn.Close()
					<-done
				}
				return client, call, cleanup
			}

			client1, call1, close1 := startClient()
			defer close1()
			created, err := call1("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
			if err != nil {
				t.Fatalf("session/new: %+v", err)
			}
			sid := acp.Decode[string](created["sessionId"])

			client2, call2, close2 := startClient()
			defer close2()

			if tc.blockOldPrompt {
				inFlightErr := make(chan *acp.Error, 1)
				go func() {
					_, pErr := client1.Call(ctx, "session/prompt", acp.Raw(map[string]any{
						"sessionId": sid,
						"prompt":    []any{map[string]string{"type": "text", "text": "slow prompt"}},
					}))
					inFlightErr <- pErr
				}()
				select {
				case <-promptStarted:
				case <-ctx.Done():
					t.Fatal("timed out waiting for in-flight prompt")
				}

				// Invalid session/load must fail without detaching client1's active session.
				if _, loadErr := call2("session/load", map[string]any{
					"sessionId": sid, "cwd": filepath.Dir(cwd), "mcpServers": []any{},
				}); loadErr == nil || loadErr.Code != -32602 {
					t.Fatalf("invalid load error = %+v, want -32602", loadErr)
				}

				if _, loadErr := call2("session/load", map[string]any{
					"sessionId": sid, "cwd": cwd, "mcpServers": []any{},
				}); loadErr != nil {
					t.Fatalf("reconnect session/load failed: %+v", loadErr)
				}

				select {
				case pErr := <-inFlightErr:
					if pErr == nil {
						t.Fatal("expected displaced in-flight prompt to fail")
					}
				case <-ctx.Done():
					t.Fatal("timed out waiting for displaced prompt to exit")
				}
			} else {
				// Persist binding first via one prompt on client1.
				if _, pErr := call1("session/prompt", map[string]any{
					"sessionId": sid,
					"prompt":    []any{map[string]string{"type": "text", "text": "first turn"}},
				}); pErr != nil {
					t.Fatalf("client1 prompt: %+v", pErr)
				}

				// Invalid load on client2 must leave client1 attached.
				if _, loadErr := call2("session/load", map[string]any{
					"sessionId": sid, "cwd": filepath.Dir(cwd), "mcpServers": []any{},
				}); loadErr == nil || loadErr.Code != -32602 {
					t.Fatalf("invalid load error = %+v, want -32602", loadErr)
				}
				if _, pErr := call1("session/prompt", map[string]any{
					"sessionId": sid,
					"prompt":    []any{map[string]string{"type": "text", "text": "still attached"}},
				}); pErr != nil {
					t.Fatalf("client1 prompt after rejected load: %+v", pErr)
				}

				// Valid load on client2 detaches client1 and takes over the session.
				if _, loadErr := call2("session/load", map[string]any{
					"sessionId": sid, "cwd": cwd, "mcpServers": []any{},
				}); loadErr != nil {
					t.Fatalf("reconnect session/load failed: %+v", loadErr)
				}
			}

			// Old client can no longer mutate the detached session.
			if _, pErr := call1("session/prompt", map[string]any{
				"sessionId": sid,
				"prompt":    []any{map[string]string{"type": "text", "text": "stale client"}},
			}); pErr == nil || !strings.Contains(pErr.Message, "load the session successfully") {
				t.Fatalf("stale client prompt error = %+v, want detached error", pErr)
			}

			// New client owns the session and can send prompts.
			if _, pErr := call2("session/prompt", map[string]any{
				"sessionId": sid,
				"prompt":    []any{map[string]string{"type": "text", "text": "after reconnect"}},
			}); pErr != nil {
				t.Fatalf("client2 prompt: %+v", pErr)
			}
			_ = client2

			// Client1 can also reclaim the session back later via session/load.
			if _, loadErr := call1("session/load", map[string]any{
				"sessionId": sid, "cwd": cwd, "mcpServers": []any{},
			}); loadErr != nil {
				t.Fatalf("reclaim back to client1 failed: %+v", loadErr)
			}
		})
	}
}

func TestModelSwitchRecoversFromMissingNativeRollout(t *testing.T) {
	for _, seenBeforeSwitch := range []bool{false, true} {
		name := "unseen_binding"
		if seenBeforeSwitch {
			name = "deleted_rollout"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cwd, store := t.TempDir(), session.Store(t.TempDir())

			var mu sync.Mutex
			codexSeq := 0
			rollouts := make(map[string]bool)
			var codexLoadCalls int
			var promptsOnCodex []string

			codexModel := acp.Raw([]acp.Object{{
				"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
				"currentValue": acp.Raw("gpt-5"),
				"options":      acp.Raw([]map[string]string{{"value": "gpt-5", "name": "GPT-5"}}),
			}})
			agyModel := acp.Raw([]acp.Object{{
				"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
				"currentValue": acp.Raw("gemini"),
				"options":      acp.Raw([]map[string]string{{"value": "gemini", "name": "Gemini"}}),
			}})

			codexDef := backend.Definition{ID: "codex", Name: "Codex", Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
				peer := acp.NewPeer(in, out)
				return peer.Read(func(msg acp.Message) {
					params := acp.Decode[acp.Object](msg.Params)
					mu.Lock()
					defer mu.Unlock()
					switch msg.Method {
					case "initialize":
						peer.Reply(msg.ID, acp.Raw(acp.Object{
							"protocolVersion":   acp.Raw(1),
							"agentCapabilities": acp.Raw(map[string]bool{"loadSession": true}),
						}), nil)
					case "session/new":
						codexSeq++
						id := fmt.Sprintf("codex-thread-%d", codexSeq)
						peer.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw(id), "configOptions": codexModel}), nil)
					case "session/load":
						codexLoadCalls++
						id := acp.Decode[string](params["sessionId"])
						if !rollouts[id] {
							peer.Reply(msg.ID, nil, acp.Failure(-32603, fmt.Sprintf(`{"details": "no rollout found for thread id %s"}`, id)))
							return
						}
						peer.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": codexModel}), nil)
					case "session/prompt":
						id := acp.Decode[string](params["sessionId"])
						rollouts[id] = true
						var sb strings.Builder
						for _, b := range acp.Decode[[]acp.Object](params["prompt"]) {
							sb.WriteString(acp.Decode[string](b["text"]))
							sb.WriteByte('\n')
						}
						promptsOnCodex = append(promptsOnCodex, sb.String())
						peer.Reply(msg.ID, acp.Raw(acp.Object{"stopReason": acp.Raw("end_turn")}), nil)
					}
				})
			}}

			agyDef := backend.Definition{ID: "antigravity", Name: "Antigravity", Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
				peer := acp.NewPeer(in, out)
				return peer.Read(func(msg acp.Message) {
					switch msg.Method {
					case "initialize":
						peer.Reply(msg.ID, acp.Raw(acp.Object{"protocolVersion": acp.Raw(1)}), nil)
					case "session/new":
						peer.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw("agy-thread"), "configOptions": agyModel}), nil)
					case "session/prompt":
						peer.Reply(msg.ID, acp.Raw(acp.Object{"stopReason": acp.Raw("end_turn")}), nil)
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
				_ = session.Serve(ctx, out, out, []backend.Definition{codexDef, agyDef}, "codex", store, session.Options{
					ModelCatalog: func(id string) json.RawMessage {
						if id == "codex" {
							return codexModel
						}
						return agyModel
					},
				})
			}()
			client := acp.NewPeer(in, in)
			go func() { _ = client.Read(func(acp.Message) {}) }()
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

			if seenBeforeSwitch {
				call("session/prompt", map[string]any{
					"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "first-on-codex"}},
				})
			}

			// Switch to antigravity, run a prompt there, then expire any codex rollout on disk.
			call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "acpcli/model", "value": "antigravity/gemini"})
			call("session/prompt", map[string]any{
				"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "middle-on-agy"}},
			})
			mu.Lock()
			clear(rollouts)
			mu.Unlock()

			// Switching back to codex must succeed even when codex has no rollout on disk.
			res := call("session/set_config_option", map[string]string{"sessionId": sid, "configId": "acpcli/model", "value": "codex/gpt-5"})
			opts := acp.Decode[[]acp.Object](res["configOptions"])
			if got := acp.Decode[string](opts[0]["currentValue"]); got != "codex/gpt-5" {
				t.Fatalf("model after switch = %q, want codex/gpt-5", got)
			}
			call("session/prompt", map[string]any{
				"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "after-fallback"}},
			})

			mu.Lock()
			defer mu.Unlock()
			if !seenBeforeSwitch && codexLoadCalls != 0 {
				t.Fatalf("expected Seen==0 to skip session/load, got %d load calls", codexLoadCalls)
			}
			if seenBeforeSwitch && codexLoadCalls != 1 {
				t.Fatalf("expected Seen>0 to attempt session/load once before fallback, got %d", codexLoadCalls)
			}
			lastPrompt := promptsOnCodex[len(promptsOnCodex)-1]
			if !strings.Contains(lastPrompt, "middle-on-agy") {
				t.Fatalf("expected handoff context in resumed prompt, got %q", lastPrompt)
			}
			if seenBeforeSwitch && !strings.Contains(lastPrompt, "first-on-codex") {
				t.Fatalf("expected earlier codex turn re-included after rollout loss, got %q", lastPrompt)
			}
		})
	}
}

func TestFailedPromptClearsPendingAndAllowsNextTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cwd, store := t.TempDir(), session.Store(t.TempDir())

	var mu sync.Mutex
	failNext := true
	var agyPrompts []string
	var codexEvents, agyEvents []acp.Object

	codexModel := acp.Raw([]acp.Object{{
		"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
		"currentValue": acp.Raw("gpt-5"),
		"options":      acp.Raw([]map[string]string{{"value": "gpt-5", "name": "GPT-5"}}),
	}})
	agyModel := acp.Raw([]acp.Object{{
		"id": acp.Raw("model"), "category": acp.Raw("model"), "type": acp.Raw("select"),
		"currentValue": acp.Raw("gemini"),
		"options":      acp.Raw([]map[string]string{{"value": "gemini", "name": "Gemini"}}),
	}})

	codexDef := backend.Definition{ID: "codex", Name: "Codex", Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
		peer := acp.NewPeer(in, out)
		return peer.Read(func(msg acp.Message) {
			params := acp.Decode[acp.Object](msg.Params)
			switch msg.Method {
			case "initialize":
				peer.Reply(msg.ID, acp.Raw(acp.Object{
					"protocolVersion":   acp.Raw(1),
					"agentCapabilities": acp.Raw(map[string]bool{"loadSession": true}),
				}), nil)
			case "session/new":
				peer.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw("codex-thread"), "configOptions": codexModel}), nil)
			case "session/load":
				mu.Lock()
				replay := slices.Clone(codexEvents)
				mu.Unlock()
				for _, ev := range replay {
					sendHistoryTestEvent(peer, "codex-thread", ev)
				}
				peer.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": codexModel}), nil)
			case "session/prompt":
				mu.Lock()
				shouldFail := failNext
				failNext = false
				mu.Unlock()
				if shouldFail {
					peer.Reply(msg.ID, nil, acp.Failure(-32603, "upstream prompt failure"))
					return
				}
				blocks := acp.Decode[[]acp.Object](params["prompt"])
				mu.Lock()
				for _, b := range blocks {
					codexEvents = append(codexEvents, acp.Object{"sessionUpdate": acp.Raw("user_message_chunk"), "content": acp.Raw(b)})
				}
				codexEvents = append(codexEvents, acp.Object{"sessionUpdate": acp.Raw("agent_message_chunk"), "content": acp.Raw(map[string]string{"type": "text", "text": "ok"})})
				mu.Unlock()
				peer.Reply(msg.ID, acp.Raw(acp.Object{"stopReason": acp.Raw("end_turn")}), nil)
			}
		})
	}}

	agyDef := backend.Definition{ID: "antigravity", Name: "Antigravity", Run: func(_ context.Context, _ string, in io.Reader, out io.Writer) error {
		peer := acp.NewPeer(in, out)
		return peer.Read(func(msg acp.Message) {
			params := acp.Decode[acp.Object](msg.Params)
			switch msg.Method {
			case "initialize":
				peer.Reply(msg.ID, acp.Raw(acp.Object{
					"protocolVersion":   acp.Raw(1),
					"agentCapabilities": acp.Raw(map[string]bool{"loadSession": true}),
				}), nil)
			case "session/new":
				peer.Reply(msg.ID, acp.Raw(acp.Object{"sessionId": acp.Raw("agy-thread"), "configOptions": agyModel}), nil)
			case "session/load":
				mu.Lock()
				replay := slices.Clone(agyEvents)
				mu.Unlock()
				for _, ev := range replay {
					sendHistoryTestEvent(peer, "agy-thread", ev)
				}
				peer.Reply(msg.ID, acp.Raw(acp.Object{"configOptions": agyModel}), nil)
			case "session/prompt":
				var sb strings.Builder
				blocks := acp.Decode[[]acp.Object](params["prompt"])
				mu.Lock()
				for _, b := range blocks {
					sb.WriteString(acp.Decode[string](b["text"]))
					agyEvents = append(agyEvents, acp.Object{"sessionUpdate": acp.Raw("user_message_chunk"), "content": acp.Raw(b)})
				}
				agyEvents = append(agyEvents, acp.Object{"sessionUpdate": acp.Raw("agent_message_chunk"), "content": acp.Raw(map[string]string{"type": "text", "text": "agy-ok"})})
				agyPrompts = append(agyPrompts, sb.String())
				mu.Unlock()
				peer.Reply(msg.ID, acp.Raw(acp.Object{"stopReason": acp.Raw("end_turn")}), nil)
			}
		})
	}}

	connect := func() (*acp.Peer, func()) {
		in, out := net.Pipe()
		deadline, _ := ctx.Deadline()
		_ = in.SetDeadline(deadline)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer out.Close()
			_ = session.Serve(ctx, out, out, []backend.Definition{codexDef, agyDef}, "codex", store, session.Options{
				ModelCatalog: func(id string) json.RawMessage {
					if id == "codex" {
						return codexModel
					}
					return agyModel
				},
			})
		}()
		client := acp.NewPeer(in, in)
		go func() { _ = client.Read(func(acp.Message) {}) }()
		return client, func() {
			_ = in.Close()
			<-done
		}
	}

	client, closeClient := connect()
	call := func(p *acp.Peer, method string, params any) acp.Object {
		t.Helper()
		res, err := p.Call(ctx, method, acp.Raw(params))
		if err != nil {
			t.Fatalf("%s: %+v", method, err)
		}
		return acp.Decode[acp.Object](res)
	}
	call(client, "initialize", map[string]int{"protocolVersion": 1})
	sid := acp.Decode[string](call(client, "session/new", map[string]string{"cwd": cwd})["sessionId"])

	// First turn succeeds so Codex has an established turn.
	failNext = false
	call(client, "session/prompt", map[string]any{
		"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "good-turn"}},
	})

	// Next turn fails inside backend session/prompt.
	mu.Lock()
	failNext = true
	mu.Unlock()
	if _, err := client.Call(ctx, "session/prompt", acp.Raw(map[string]any{
		"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "failed-turn"}},
	})); err == nil || !strings.Contains(err.Message, "upstream prompt failure") {
		t.Fatalf("expected upstream prompt failure, got %+v", err)
	}

	// Retry on the same backend and after switching backends must both work without "previous turn status is unknown".
	call(client, "session/prompt", map[string]any{
		"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "retry-turn"}},
	})
	call(client, "session/set_config_option", map[string]string{"sessionId": sid, "configId": "acpcli/model", "value": "antigravity/gemini"})
	call(client, "session/prompt", map[string]any{
		"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": "after-switch"}},
	})
	closeClient()

	// Reconnecting via session/load with the failed/cancelled turn in history must also succeed cleanly.
	client2, closeClient2 := connect()
	defer closeClient2()
	call(client2, "initialize", map[string]int{"protocolVersion": 1})
	_ = call(client2, "session/load", map[string]any{"sessionId": sid, "cwd": cwd, "mcpServers": []any{}})

	mu.Lock()
	defer mu.Unlock()
	if len(agyPrompts) != 1 || !strings.Contains(agyPrompts[0], "retry-turn") {
		t.Fatalf("agyPrompts = %v", agyPrompts)
	}
}
