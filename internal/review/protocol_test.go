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
