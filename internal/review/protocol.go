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

// ToBackend rewrites real workspace paths in outgoing ACP params to mount paths.
// When cwd is a symlink, the resolved source path is also mapped.
func (w *Workspace) ToBackend(params acp.Object) acp.Object {
	params = mapObject(params, w.Real, w.Mount)
	if w.source != w.Real {
		params = mapObject(params, w.source, w.Mount)
	}
	return params
}

// ToClient is the inverse of ToBackend: it rewrites mount paths back to real workspace paths
// so temporary overlay paths never leak into the client UI.
func (w *Workspace) ToClient(params acp.Object) acp.Object {
	params = mapObject(params, w.Mount, w.Real)
	if w.source != w.Real && w.source != "" {
		params = mapObject(params, w.source, w.Real)
	}
	return params
}

// mapObject recursively walks nested objects, arrays, and strings to replace every occurrence of from with to.
// Walking the entire JSON tree (rather than only whitelisted fields like cwd/path/uri/text) ensures
// paths inside mcpServers args, plan entries, and toolCall titles are also rewritten consistently.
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
	// file://localhost/... takes this branch too: url.Parse places the path in uri.Path regardless of host.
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

// RewriteText rewrites mount and source paths in streaming text chunks back to real paths.
// When final is false, a trailing suffix that could prefix a target path is held in tail until the next chunk or flush
// so paths split across chunk boundaries are still recognized. prev holds a short lookbehind for split file:// prefixes.
func (w *Workspace) RewriteText(prev, text string, final bool) (visible, tail string) {
	return rewriteStreamingText(prev, text, w.clientTargets(), w.Real, final)
}

const LookbehindLimit = len("file://localhost")

// NextLookbehind appends emitted text to prev and trims it to LookbehindLimit,
// retaining just enough context to recognize prefixes such as file://localhost.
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

// replaceEmbedded replaces only complete path occurrences rather than arbitrary substrings.
// The preceding rune cannot be a path character (letters, digits, /, _, -, .), except after file:// or file://localhost;
// the following rune must be /, end of string, or punctuation/whitespace such as quotes, backticks, or semicolons.
// This handles backtick- and punctuation-wrapped paths without corrupting sibling names like /a/b-evil.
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

// FileRequest handles backend-initiated ACP file read/write callbacks.
// Paths are confined inside the overlay mount so file-tool edits land in the same isolated workspace as shell edits;
// symlinks, binary files, and text files larger than 8 MiB are rejected.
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
