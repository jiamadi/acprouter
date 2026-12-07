package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jiamadi/acpcli/internal/pool"
	"github.com/jiamadi/acpcli/internal/providers"
	"github.com/jiamadi/acpcli/internal/review"
	"github.com/jiamadi/acpcli/internal/session"
)

// ServeBackends assembles all configured backends into a shared ACP service.
// Each backend gets a shared process pool with optional prewarming, and each client connection gets its own session router.
// Note that Review mode uses unpooled definitions: tool process cwds must live inside each session's mount,
// and a shared process cannot provide separate cwds per session.
func ServeBackends(ctx context.Context, socket string, store session.Store, defaultBackend, prewarm, approval string, options session.Options) error {
	if options.Review {
		if err := review.Check(); err != nil {
			return err
		}
	}
	definitions, err := providers.Configured(approval)
	if err != nil {
		return err
	}
	providers.LogApprovals(definitions)
	base, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	poolCtx, cancel := context.WithCancel(ctx)
	shared := make(map[string]*pool.Pool, len(definitions))
	defer func() {
		cancel()
		for _, instance := range shared {
			instance.Wait()
		}
	}()
	pooled := slices.Clone(definitions)
	for i, definition := range definitions {
		instance := pool.New(poolCtx, definition, base)
		shared[definition.ID] = instance
		pooled[i] = instance.Definition()
	}
	options.KeepBackendsWarm = true
	options.Sessions = &session.Registry{}
	options.ModelCatalog = func(id string) json.RawMessage {
		if instance := shared[id]; instance != nil {
			return instance.Catalog()
		}
		return nil
	}
	return Serve(ctx, socket, func() error {
		return prewarmBackends(ctx, shared, prewarm)
	}, func(ctx context.Context, conn io.ReadWriter) error {
		client, in, err := readClientOptions(conn)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		backendID, settings := defaultBackend, options
		if client.Backend != nil {
			backendID = *client.Backend
		}
		if client.HideTools != nil {
			settings.HideTools, err = session.ParseToolKinds(*client.HideTools)
			if err != nil {
				return err
			}
		}
		if client.Review != nil {
			settings.Review = *client.Review
		}
		selected := pooled
		if settings.Review {
			if err := review.Check(); err != nil {
				return err
			}
			// In Review mode the backend process must run directly with the overlay mount as its cwd
			// so shell and file tools see the isolated workspace, which precludes using the shared pool.
			selected = definitions
		}
		return session.Serve(ctx, in, conn, selected, backendID, store, settings)
	})
}

func prewarmBackends(ctx context.Context, instances map[string]*pool.Pool, list string) error {
	if strings.TrimSpace(list) == "" {
		return nil
	}
	targets := make(map[string]*pool.Pool)
	for _, name := range strings.Split(list, ",") {
		id := strings.TrimSpace(name)
		instance := instances[id]
		if instance == nil {
			return fmt.Errorf("unknown prewarm backend %q", id)
		}
		targets[id] = instance
	}
	var workers sync.WaitGroup
	for id, instance := range targets {
		workers.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			start := time.Now()
			if err := instance.Prewarm(ctx); err != nil {
				log.Printf("backend prewarm failed target=%s error=%q", id, err.Error())
				return
			}
			log.Printf("backend prewarm ready target=%s elapsed=%s", id, time.Since(start).Round(time.Millisecond))
		})
	}
	workers.Wait()
	return nil
}
