package session

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/review"
)

func chunkMessage(sessionID, kind, text string) acp.Message {
	return acp.Message{
		Method: "session/update",
		Params: acp.Raw(acp.Object{
			"sessionId": acp.Raw(sessionID),
			"update": acp.Raw(acp.Object{
				"sessionUpdate": acp.Raw(kind),
				"content": acp.Raw(map[string]string{
					"type": "text",
					"text": text,
				}),
			}),
		}),
	}
}

func TestReviewStreamSplitPathsAndOrdering(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	front := acp.NewPeer(inR, outW)
	received := make(chan acp.Message, 32)
	readerPeer := acp.NewPeer(outR, io.Discard)
	go func() {
		_ = readerPeer.Read(func(msg acp.Message) {
			received <- msg
		})
	}()

	w := &review.Workspace{
		Real:  "/home/yu/proj/acprouter",
		Mount: "/tmp/acprouter-3626616242/view/acprouter",
	}
	r := &router{ctx: context.Background(), front: front}
	s := &session{router: r, id: "sess-1"}
	b := &connection{
		review:   w,
		nativeID: "native-1",
		active:   true,
	}
	b.reviewStream = newReviewStream(s, b)
	defer b.reviewStream.close()

	readText := func() (string, string) {
		t.Helper()
		select {
		case msg := <-received:
			chunk, ok := readReviewChunk(msg)
			if !ok {
				t.Fatalf("expected text chunk, got %+v", msg)
			}
			if gotID := acp.Decode[string](chunk.params["sessionId"]); gotID != "sess-1" {
				t.Fatalf("sessionId = %q, want sess-1", gotID)
			}
			return chunk.kind, chunk.text
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for forwarded chunk")
			return "", ""
		}
	}

	// Short trailing slash flushes after reviewChunkIdle.
	s.fromBackend(b, chunkMessage("native-1", "agent_message_chunk", "Ready? /"))
	if kind, text := readText(); kind != "agent_message_chunk" || text != "Ready? " {
		t.Fatalf("got (%q, %q), want (agent_message_chunk, %q)", kind, text, "Ready? ")
	}
	if kind, text := readText(); kind != "agent_message_chunk" || text != "/" {
		t.Fatalf("got (%q, %q), want (agent_message_chunk, %q)", kind, text, "/")
	}

	// Long overlay prefix stays buffered past reviewChunkIdle until completed.
	s.fromBackend(b, chunkMessage("native-1", "agent_message_chunk", "See [f](file:///tmp/acprouter-"))
	if kind, text := readText(); kind != "agent_message_chunk" || text != "See [f](file://" {
		t.Fatalf("got (%q, %q)", kind, text)
	}
	select {
	case msg := <-received:
		t.Fatalf("long overlay prefix escaped early: %+v", msg)
	case <-time.After(2 * reviewChunkIdle):
	}
	s.fromBackend(b, chunkMessage("native-1", "agent_message_chunk", "3626616242/view/acprouter/a.go)"))
	if kind, text := readText(); kind != "agent_message_chunk" || text != "/home/yu/proj/acprouter/a.go)" {
		t.Fatalf("got (%q, %q), want rewritten path", kind, text)
	}

	// Switching from thought chunk to message chunk flushes and rewrites the thought tail first.
	s.fromBackend(b, chunkMessage("native-1", "agent_thought_chunk", "check "+w.Mount))
	if kind, text := readText(); kind != "agent_thought_chunk" || text != "check " {
		t.Fatalf("got (%q, %q)", kind, text)
	}
	s.fromBackend(b, chunkMessage("native-1", "agent_message_chunk", "done "+w.Mount))
	if kind, text := readText(); kind != "agent_thought_chunk" || text != w.Real {
		t.Fatalf("thought tail = (%q, %q), want %q", kind, text, w.Real)
	}
	if kind, text := readText(); kind != "agent_message_chunk" || text != "done " {
		t.Fatalf("message prefix = (%q, %q)", kind, text)
	}
	b.reviewStream.flush(true)
	if kind, text := readText(); kind != "agent_message_chunk" || text != w.Real {
		t.Fatalf("flushed message tail = (%q, %q), want %q", kind, text, w.Real)
	}
}

func TestRewriteReplayMessages(t *testing.T) {
	w := &review.Workspace{
		Real:  "/home/yu/proj/acprouter",
		Mount: "/tmp/acprouter-3626616242/view/acprouter",
	}
	msgs := []acp.Message{
		chunkMessage("s", "user_message_chunk", "open "+w.Mount+"/main.go"),
		chunkMessage("s", "agent_message_chunk", "[main.go](file:///tmp/acprouter-"),
		chunkMessage("s", "agent_message_chunk", "3626616242/view/acprouter/main.go)"),
	}
	got := rewriteReplayMessages(w, msgs)
	var agent strings.Builder
	for _, msg := range got {
		chunk, ok := readReviewChunk(msg)
		if ok && chunk.kind == "agent_message_chunk" {
			agent.WriteString(chunk.text)
		}
	}
	if want := "[main.go](file://" + w.Real + "/main.go)"; agent.String() != want {
		t.Fatalf("replayed agent = %q, want %q", agent.String(), want)
	}
}
