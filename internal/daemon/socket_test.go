package daemon

import (
	"bytes"
	"io"
	"testing"
)

func TestReadClientOptionsPreservesACPInput(t *testing.T) {
	const acp = "{\"jsonrpc\":\"2.0\",\"method\":\"initialize\"}\n"
	for _, prefix := range []string{"", "\x00{\"backend\":\"codex\",\"review\":false}\n"} {
		options, input, err := readClientOptions(bytes.NewBufferString(prefix + acp))
		if err != nil {
			t.Fatal(err)
		}
		if prefix == "" {
			if options != (ClientOptions{}) {
				t.Fatalf("unexpected overrides: %+v", options)
			}
		} else if options.Backend == nil || *options.Backend != "codex" || options.Review == nil || *options.Review {
			t.Fatalf("incorrect overrides: %+v", options)
		}
		payload, err := io.ReadAll(input)
		if err != nil || string(payload) != acp {
			t.Fatalf("ACP input = %q, err = %v", payload, err)
		}
	}
}
