package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/jiamadi/acpcli/internal/acp"
)

func (w *Workspace) ToBackend(params acp.Object) acp.Object {
	params = mapObject(params, w.Real, w.Mount)
	if w.source != w.Real {
		params = mapObject(params, w.source, w.Mount)
	}
	return params
}

func (w *Workspace) ToClient(params acp.Object) acp.Object {
	params = mapObject(params, w.Mount, w.Real)
	if w.source != w.Real && w.source != "" {
		params = mapObject(params, w.source, w.Real)
	}
	return params
}

// mapObject rewrites every occurrence of from with to, in any nested
// object/array/string. Unlike the previous whitelist (cwd/path/uri/text
// only, prompt/update/... recursion only), this keeps mcpServers args,
// plan entries, toolCall titles and other string fields from leaking
// the Mount path to the client (or the Real path to the backend).
func mapObject(params acp.Object, from, to string) acp.Object {
	if params == nil {
		return nil
	}
	mapped := make(acp.Object, len(params))
	for key, value := range params {
		mapped[key] = mapRaw(value, from, to)
	}
	return mapped
}

func mapRaw(raw json.RawMessage, from, to string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	switch raw[0] {
	case '{':
		object := acp.Decode[acp.Object](raw)
		if object == nil {
			return raw
		}
		return acp.Raw(mapObject(object, from, to))
	case '[':
		var elems []json.RawMessage
		if err := json.Unmarshal(raw, &elems); err != nil {
			return raw
		}
		mapped := make([]json.RawMessage, len(elems))
		changed := false
		for i, elem := range elems {
			mapped[i] = mapRaw(elem, from, to)
			if string(mapped[i]) != string(elem) {
				changed = true
			}
		}
		if !changed {
			return raw
		}
		return acp.Raw(mapped)
	case '"':
		s := acp.Decode[string](raw)
		if next, ok := mapString(s, from, to); ok {
			return acp.Raw(next)
		}
		return raw
	default:
		return raw
	}
}

func mapString(s, from, to string) (string, bool) {
	if s == "" {
		return s, false
	}
	if rel, ok := Relative(from, s); ok {
		return filepath.Join(to, rel), true
	}
	// file://localhost/... enters the same branch: url.Parse puts the
	// path in uri.Path regardless of the host.
	if uri, err := url.Parse(s); err == nil && uri.Scheme == "file" {
		if rel, ok := Relative(from, uri.Path); ok {
			uri.Path, uri.RawPath = filepath.Join(to, rel), ""
			return uri.String(), true
		}
	}
	if strings.Contains(s, from) {
		next := replaceEmbedded(s, from, to)
		if next != s {
			return next, true
		}
	}
	return s, false
}

func (w *Workspace) clientTargets() []string {
	var targets []string
	if w.Mount != "" {
		targets = append(targets, w.Mount)
	}
	if w.source != "" && w.source != w.Real && w.source != w.Mount {
		targets = append(targets, w.source)
	}
	return targets
}

// RewriteText maps mount and source paths in a streamed text chunk back to Real.
// When final is false, any trailing suffix that may begin a target path (or an
// exact target awaiting its path-end boundary) is withheld in tail until the
// next chunk or flush. prev provides a short lookbehind of already-emitted text
// so file:// prefixes split across chunks are still recognized.
func (w *Workspace) RewriteText(prev, text string, final bool) (visible, tail string) {
	return rewriteStreamingText(prev, text, w.clientTargets(), w.Real, final)
}

const LookbehindLimit = len("file://localhost")

// NextLookbehind appends emitted text to prev and trims to LookbehindLimit.
func NextLookbehind(prev, emitted string) string {
	combined := prev + emitted
	if len(combined) <= LookbehindLimit {
		return combined
	}
	return combined[len(combined)-LookbehindLimit:]
}

func rewriteStreamingText(prev, text string, targets []string, to string, final bool) (visible, tail string) {
	if len(targets) == 0 || text == "" {
		return text, ""
	}
	end := len(text)
	if !final {
		for _, from := range targets {
			if from == "" {
				continue
			}
			for n := min(len(text), len(from)-1); n > 0; n-- {
				if strings.HasSuffix(text, from[:n]) {
					end = min(end, len(text)-n)
					break
				}
			}
		}
	}

	var out strings.Builder
	written := 0
	pos := 0
	for pos < end {
		idx := -1
		matchLen := 0
		for _, from := range targets {
			if from == "" {
				continue
			}
			i := strings.Index(text[pos:], from)
			if i < 0 {
				continue
			}
			i += pos
			if idx < 0 || i < idx || (i == idx && len(from) > matchLen) {
				idx = i
				matchLen = len(from)
			}
		}
		if idx < 0 || idx >= end {
			break
		}
		after := idx + matchLen
		if !isPathStartWithContext(prev, text[:idx]) {
			pos = idx + 1
			continue
		}
		if after == len(text) && !final {
			end = min(end, idx)
			break
		}
		if !isPathEnd(text[after:]) {
			pos = idx + 1
			continue
		}
		out.WriteString(text[written:idx])
		out.WriteString(to)
		written = after
		pos = after
	}
	if written == 0 {
		return text[:end], text[end:]
	}
	if written < end {
		out.WriteString(text[written:end])
	}
	return out.String(), text[max(end, written):]
}

// replaceEmbedded swaps full-path occurrences only: the character
// before from must not be a path character (letters/digits//_-.,
// except a file:// or file://localhost prefix), and the character
// after from must be /, the end, or a non-path character such as a
// quote, backtick, semicolon or whitespace. That maps backtick-quoted
// and punctuated paths the old regex missed, without touching
// sibling names like /a/b-evil.
func replaceEmbedded(s, from, to string) string {
	visible, _ := rewriteStreamingText("", s, []string{from}, to, true)
	return visible
}

func isPathStartWithContext(prev, before string) bool {
	if before == "" && prev == "" {
		return true
	}
	ctx := before
	if len(ctx) < LookbehindLimit && prev != "" {
		if len(prev) > LookbehindLimit-len(ctx) {
			prev = prev[len(prev)-(LookbehindLimit-len(ctx)):]
		}
		ctx = prev + ctx
	}
	if strings.HasSuffix(ctx, "file://") || strings.HasSuffix(ctx, "file://localhost") {
		return true
	}
	return !isPathChar(ctx[len(ctx)-1])
}

func isPathEnd(tail string) bool {
	if tail == "" {
		return true
	}
	c := tail[0]
	return c == '/' || !isPathChar(c)
}

func isPathChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '/' || c == '_' || c == '-' || c == '.'
}

// FileRequest keeps backend-native ACP file writes in the same view as shell writes.
func (w *Workspace) FileRequest(method string, params acp.Object) (any, error) {
	params = w.ToBackend(params)
	rel, ok := Relative(w.Mount, acp.Decode[string](params["path"]))
	if !ok || rel == "." || excluded(rel) {
		return nil, errors.New("file callback requires a path in the review workspace")
	}
	root, err := os.OpenRoot(w.Mount)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if _, err := regular(w.Mount, rel); err != nil {
		if method != "fs/write_text_file" || !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if method == "fs/write_text_file" {
		var content string
		if len(params["content"]) == 0 || bytes.Equal(params["content"], []byte("null")) ||
			json.Unmarshal(params["content"], &content) != nil {
			return nil, errors.New("file callback requires string content")
		}
		if len(content) > MaxTextSize || strings.IndexByte(content, 0) >= 0 {
			return nil, errors.New("file callback requires UTF-8 text up to 8 MiB")
		}
		if err := root.MkdirAll(filepath.Dir(rel), 0755); err != nil {
			return nil, err
		}
		return struct{}{}, root.WriteFile(rel, []byte(content), 0644)
	}
	file, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := readTextBytes(file)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("file callback requires UTF-8 text")
	}
	text := string(data)
	line := acp.Decode[int](params["line"])
	limit := acp.Decode[int](params["limit"])
	if line < 0 || limit < 0 {
		return nil, errors.New("line and limit must be non-negative")
	}
	if line > 1 || limit > 0 {
		lines := strings.SplitAfter(text, "\n")
		start := min(max(line-1, 0), len(lines))
		lines = lines[start:]
		if limit > 0 {
			lines = lines[:min(limit, len(lines))]
		}
		text = strings.Join(lines, "")
	}
	return map[string]string{"content": text}, nil
}
