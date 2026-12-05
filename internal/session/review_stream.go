package session

import (
	"maps"
	"sync"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/review"
)

const (
	reviewChunkIdle     = 25 * time.Millisecond
	reviewChunkPathIdle = 2 * time.Second
)

type reviewChunk struct {
	msg     acp.Message
	params  acp.Object
	update  acp.Object
	content acp.Object
	kind    string
	text    string
}

func readReviewChunk(msg acp.Message) (reviewChunk, bool) {
	if msg.Method != "session/update" {
		return reviewChunk{}, false
	}
	params := acp.Decode[acp.Object](msg.Params)
	update := acp.Decode[acp.Object](params["update"])
	kind := acp.Decode[string](update["sessionUpdate"])
	if kind != "agent_message_chunk" && kind != "agent_thought_chunk" {
		return reviewChunk{}, false
	}
	content := acp.Decode[acp.Object](update["content"])
	if acp.Decode[string](content["type"]) != "text" {
		return reviewChunk{}, false
	}
	return reviewChunk{
		msg:     msg,
		params:  params,
		update:  update,
		content: content,
		kind:    kind,
		text:    acp.Decode[string](content["text"]),
	}, true
}

func (c reviewChunk) withText(text string) acp.Message {
	content := maps.Clone(c.content)
	content["text"] = acp.Raw(text)
	update := maps.Clone(c.update)
	update["content"] = acp.Raw(content)
	params := maps.Clone(c.params)
	params["update"] = acp.Raw(update)
	msg := c.msg
	msg.Params = acp.Raw(params)
	return msg
}

// reviewStream buffers trailing fragments across streaming text chunks that may start an overlay path.
// Because backend output is split arbitrarily across chunks, a path split across boundaries
// can only be recognized and rewritten back to the real path once the next chunk arrives.
type reviewStream struct {
	session *session
	conn    *connection

	mu          sync.Mutex
	closed      bool
	pendingKind string
	pending     reviewChunk
	prev        string
	tail        string
	gen         uint64
	timer       *time.Timer
}

func newReviewStream(s *session, b *connection) *reviewStream {
	return &reviewStream{session: s, conn: b}
}

func (r *reviewStream) push(chunk reviewChunk) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.pushLocked(chunk, true)
}

func (r *reviewStream) pushBuffered(chunk reviewChunk) []acp.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pushLocked(chunk, false)
}

func (r *reviewStream) pushLocked(chunk reviewChunk, send bool) []acp.Message {
	var out []acp.Message
	if r.pendingKind != "" && r.pendingKind != chunk.kind {
		out = append(out, r.flushLocked(true, send)...)
	}
	visible, tail := r.conn.review.RewriteText(r.prev, r.tail+chunk.text, false)
	r.prev = review.NextLookbehind(r.prev, visible)
	r.tail = tail
	r.pending = chunk
	r.pendingKind = chunk.kind
	if send {
		r.resetTimerLocked()
	}
	if visible != "" || (chunk.text == "" && tail == "") {
		msg := chunk.withText(visible)
		if send {
			r.emitLocked(msg)
		} else {
			out = append(out, msg)
		}
	}
	return out
}

func (r *reviewStream) flush(final bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushLocked(final, true)
}

func (r *reviewStream) flushBuffered(final bool) []acp.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flushLocked(final, false)
}

func (r *reviewStream) flushLocked(final, send bool) []acp.Message {
	r.stopTimerLocked()
	if r.tail == "" {
		if final {
			r.prev = ""
			r.pendingKind = ""
		}
		return nil
	}
	text := r.tail
	if final {
		text, _ = r.conn.review.RewriteText(r.prev, text, true)
	}
	r.tail = ""
	if final {
		r.prev = ""
		r.pendingKind = ""
	} else {
		r.prev = review.NextLookbehind(r.prev, text)
	}
	msg := r.pending.withText(text)
	if send && !r.closed {
		r.emitLocked(msg)
		return nil
	}
	return []acp.Message{msg}
}

func (r *reviewStream) emitLocked(msg acp.Message) {
	r.session.recordUpdate(r.conn, msg)
	_ = r.session.router.front.Send(msg)
}

func (r *reviewStream) stopTimerLocked() {
	r.gen++
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

func (r *reviewStream) resetTimerLocked() {
	r.stopTimerLocked()
	if r.tail == "" || r.closed {
		return
	}
	delay := reviewChunkIdle
	if len(r.tail) >= min(len(r.conn.review.Mount), 8) {
		delay = reviewChunkPathIdle
	}
	gen := r.gen
	r.timer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.closed || r.gen != gen || r.tail == "" {
			return
		}
		r.flushLocked(false, true)
	})
}

func (r *reviewStream) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.stopTimerLocked()
	r.tail = ""
	r.prev = ""
	r.pendingKind = ""
}

func rewriteReplayMessages(w *review.Workspace, messages []acp.Message) []acp.Message {
	if w == nil || len(messages) == 0 {
		return messages
	}
	out := make([]acp.Message, 0, len(messages))
	var pendingKind, prev, tail string
	var pending reviewChunk
	flush := func() {
		if tail == "" {
			pendingKind, prev = "", ""
			return
		}
		text, _ := w.RewriteText(prev, tail, true)
		out = append(out, pending.withText(text))
		pendingKind, prev, tail = "", "", ""
	}
	for _, msg := range messages {
		if chunk, ok := readReviewChunk(msg); ok {
			if pendingKind != "" && pendingKind != chunk.kind {
				flush()
			}
			visible, nextTail := w.RewriteText(prev, tail+chunk.text, false)
			prev = review.NextLookbehind(prev, visible)
			tail = nextTail
			pending = chunk
			pendingKind = chunk.kind
			if visible != "" || (chunk.text == "" && nextTail == "") {
				out = append(out, chunk.withText(visible))
			}
			continue
		}
		flush()
		if msg.Params != nil {
			if params := acp.Decode[acp.Object](msg.Params); params != nil {
				msg.Params = acp.Raw(w.ToClient(params))
			}
		}
		out = append(out, msg)
	}
	flush()
	return out
}
