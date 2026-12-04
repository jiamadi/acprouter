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

// replaceEmbedded swaps full-path occurrences only: the character
// before from must not be a path character (letters/digits//_-.,
// except a file:// or file://localhost prefix), and the character
// after from must be /, the end, or a non-path character such as a
// quote, backtick, semicolon or whitespace. That maps backtick-quoted
// and punctuated paths the old regex missed, without touching
// sibling names like /a/b-evil.
func replaceEmbedded(s, from, to string) string {
	var out strings.Builder
	rest := s
	for {
		i := strings.Index(rest, from)
		if i < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:i])
		after := i + len(from)
		tail := rest[after:]
		if !isPathStart(rest, i) || !isPathEnd(tail) {
			out.WriteString(from)
			rest = tail
			continue
		}
		out.WriteString(to)
		rest = tail
	}
	return out.String()
}

func isPathStart(s string, i int) bool {
	if i == 0 {
		return true
	}
	prefix := s[:i]
	if strings.HasSuffix(prefix, "file://") || strings.HasSuffix(prefix, "file://localhost") {
		return true
	}
	return !isPathChar(s[i-1])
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
