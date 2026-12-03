package backend

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
)

func TestEmbeddedAdapterCloseUnblocksTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	process, err := Start(ctx, t.TempDir(), &Definition{ID: "embedded-test",
		Run: func(_ context.Context, _ string, in io.Reader, _ io.Writer) error {
			_, err := io.Copy(io.Discard, in)
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- process.Serve(func(acp.Message) {}) }()
	process.Close()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("adapter did not shut down")
	}
}
