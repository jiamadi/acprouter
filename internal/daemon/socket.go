// Package daemon serves ACP over a private local Unix socket.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
)

// ClientOptions override the daemon defaults for one ACP connection.
type ClientOptions struct {
	Backend   *string `json:"backend,omitempty"`
	HideTools *string `json:"hideTools,omitempty"`
	Review    *bool   `json:"review,omitempty"`
}

// ACP starts with JSON. An optional NUL-prefixed line carries bridge options.
func readClientOptions(conn io.ReadWriter) (ClientOptions, io.Reader, error) {
	reader := bufio.NewReader(conn)
	var options ClientOptions
	first, err := reader.Peek(1)
	if err != nil || first[0] != 0 {
		return options, reader, err
	}
	_, _ = reader.Discard(1)
	line, err := reader.ReadSlice('\n')
	if err == nil {
		err = json.Unmarshal(line, &options)
	}
	return options, reader, err
}

func Serve(ctx context.Context, path string, prepare func() error, client func(context.Context, io.ReadWriter) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", path, err)
	}
	defer listener.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	if err := prepare(); err != nil {
		return err
	}
	var clients sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); clients.Wait() }()
	log.Printf("daemon listening socket=%s", path)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		clients.Go(func() {
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			if err := client(ctx, conn); err != nil && ctx.Err() == nil {
				log.Printf("daemon client closed error=%q", err.Error())
			}
		})
	}
}

func Connect(ctx context.Context, path string, in io.Reader, out io.Writer, options ClientOptions) error {
	conn, err := Dial(ctx, path)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if options != (ClientOptions{}) {
		if _, err := conn.Write([]byte{0}); err != nil {
			return err
		}
		if err := json.NewEncoder(conn).Encode(options); err != nil {
			return err
		}
	}
	go func() {
		_, _ = io.Copy(conn, in)
		_ = conn.CloseWrite()
	}()
	_, err = io.Copy(out, conn)
	return err
}

// Dial opens the daemon's private Unix socket.
func Dial(ctx context.Context, path string) (*net.UnixConn, error) {
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("connect to acpcli daemon at %s: %w", path, err)
	}
	return conn.(*net.UnixConn), nil
}
