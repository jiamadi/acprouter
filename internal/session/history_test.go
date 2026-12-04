package session

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/pool"
)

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
	cwd, store := t.TempDir(), Store(t.TempDir())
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
			_ = Serve(ctx, out, out, definitions, "codex", store, Options{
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
		update := historyUpdate(event)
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
