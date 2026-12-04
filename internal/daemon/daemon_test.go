package daemon_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/daemon"
)

func TestConnectPreservesACPInput(t *testing.T) {
	const payload = "{\"jsonrpc\":\"2.0\",\"method\":\"initialize\"}\n"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "acp-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "sock")
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- daemon.Serve(ctx, path, func() error {
			close(ready)
			return nil
		}, func(_ context.Context, conn io.ReadWriter) error {
			_, err := io.Copy(conn, conn)
			return err
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("start daemon: %v", err)
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	backend, review := "codex", false
	cases := []struct {
		name    string
		options daemon.ClientOptions
		want    string
	}{
		{name: "without options", want: payload},
		{name: "with options", options: daemon.ClientOptions{Backend: &backend, Review: &review},
			want: "\x00{\"backend\":\"codex\",\"review\":false}\n" + payload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := daemon.Connect(ctx, path, strings.NewReader(payload), &output, tc.options); err != nil {
				t.Fatal(err)
			}
			if output.String() != tc.want {
				t.Fatalf("socket payload = %q, want %q", output.String(), tc.want)
			}
		})
	}
}
