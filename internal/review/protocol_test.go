package review

import (
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
)

func TestMapObject(t *testing.T) {
	mount := "/tmp/acprouter-1/view/acp-router"
	real := "/home/yu/go/src/github.com/jiamadi/acp-router"

	cases := []struct {
		name  string
		input acp.Object
		want  acp.Object
	}{
		{
			name:  "exact cwd and path",
			input: acp.Object{"cwd": acp.Raw(mount + "/sub"), "path": acp.Raw(mount)},
			want:  acp.Object{"cwd": acp.Raw(real + "/sub"), "path": acp.Raw(real)},
		},
		{
			name:  "file uri and localhost uri",
			input: acp.Object{"uri": acp.Raw("file://" + mount + "/a.go")},
			want:  acp.Object{"uri": acp.Raw("file://" + real + "/a.go")},
		},
		{
			name:  "localhost uri",
			input: acp.Object{"uri": acp.Raw("file://localhost" + mount + "/a.go")},
			want:  acp.Object{"uri": acp.Raw("file://localhost" + real + "/a.go")},
		},
		{
			name:  "uri as plain path",
			input: acp.Object{"uri": acp.Raw(mount + "/a.go")},
			want:  acp.Object{"uri": acp.Raw(real + "/a.go")},
		},
		{
			name:  "embedded text and backtick text",
			input: acp.Object{"text": acp.Raw("See " + mount + "/main.go and `" + mount + "/x.go`;done")},
			want:  acp.Object{"text": acp.Raw("See " + real + "/main.go and `" + real + "/x.go`;done")},
		},
		{
			name:  "non text title and content string",
			input: acp.Object{"title": acp.Raw("Editing " + mount + "/a.go"), "content": acp.Raw("Do " + mount + "/a")},
			want:  acp.Object{"title": acp.Raw("Editing " + real + "/a.go"), "content": acp.Raw("Do " + real + "/a")},
		},
		{
			name:  "nested arrays and mcpServers args leak",
			input: acp.Object{"mcpServers": acp.Raw([]map[string]any{{"args": []string{"--cwd", mount + "/x"}}})},
			want:  acp.Object{"mcpServers": acp.Raw([]map[string]any{{"args": []string{"--cwd", real + "/x"}}})},
		},
		{
			name:  "toolCall locations",
			input: acp.Object{"toolCall": acp.Raw(map[string]any{"locations": []map[string]any{{"path": mount + "/a.go"}}})},
			want:  acp.Object{"toolCall": acp.Raw(map[string]any{"locations": []map[string]any{{"path": real + "/a.go"}}})},
		},
		{
			name:  "sibling prefix not mapped",
			input: acp.Object{"text": acp.Raw("path " + mount + "-evil/file")},
			want:  acp.Object{"text": acp.Raw("path " + mount + "-evil/file")},
		},
		{
			name:  "unrelated untouched",
			input: acp.Object{"text": acp.Raw("hello"), "n": acp.Raw(3)},
			want:  acp.Object{"text": acp.Raw("hello"), "n": acp.Raw(3)},
		},
		{
			name:  "embedded file uri in text",
			input: acp.Object{"text": acp.Raw("see file://" + mount + "/a.go here")},
			want:  acp.Object{"text": acp.Raw("see file://" + real + "/a.go here")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mapObject(tc.input, mount, real)
			for k, wantRaw := range tc.want {
				if string(got[k]) != string(wantRaw) {
					t.Errorf("%s: got %s, want %s", k, got[k], wantRaw)
				}
			}
		})
	}
}

func TestToClientAlsoMapsSource(t *testing.T) {
	w := &Workspace{Real: "/a/real", Mount: "/m/view", source: "/b/source"}
	params := acp.Object{"cwd": acp.Raw("/b/source/x")}
	got := w.ToClient(params)
	if string(got["cwd"]) != `"/a/real/x"` {
		t.Fatalf("got %s, want /a/real/x", got["cwd"])
	}
}

func TestRewriteTextAcrossAllSplits(t *testing.T) {
	w := &Workspace{
		Real:   "/home/yu/proj/acprouter",
		Mount:  "/tmp/acprouter-3626616242/view/acprouter",
		source: "/data/proj/acprouter",
	}
	input := "See [a](file://" + w.Mount + "/main.go#L1-L2), " +
		"`" + w.Mount + "/x.go`, " +
		"file://localhost" + w.source + "/y.go, " +
		"sibling " + w.Mount + "-evil/z.go, " +
		"nested /other" + w.Mount + "/k.go, " +
		"and bare " + w.Mount
	want := "See [a](file://" + w.Real + "/main.go#L1-L2), " +
		"`" + w.Real + "/x.go`, " +
		"file://localhost" + w.Real + "/y.go, " +
		"sibling " + w.Mount + "-evil/z.go, " +
		"nested /other" + w.Mount + "/k.go, " +
		"and bare " + w.Real

	for split := range len(input) + 1 {
		v1, tail := w.RewriteText("", input[:split], false)
		prev := NextLookbehind("", v1)
		v2, rem := w.RewriteText(prev, tail+input[split:], true)
		if rem != "" {
			t.Fatalf("split %d: unexpected remaining tail %q", split, rem)
		}
		if v1+v2 != want {
			t.Fatalf("split %d:\n got: %q\nwant: %q", split, v1+v2, want)
		}
	}

	// Verify small 3-byte chunks also preserve exact output.
	var out, prev, tail string
	for i := 0; i < len(input); i += 3 {
		end := min(i+3, len(input))
		v, nextTail := w.RewriteText(prev, tail+input[i:end], false)
		out += v
		prev = NextLookbehind(prev, v)
		tail = nextTail
	}
	v, rem := w.RewriteText(prev, tail, true)
	if rem != "" {
		t.Fatalf("final tail = %q", rem)
	}
	if out+v != want {
		t.Fatalf("3-byte chunks:\n got: %q\nwant: %q", out+v, want)
	}
}
