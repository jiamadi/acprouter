package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/urfave/cli/v3"

	"github.com/jiamadi/acpcli/internal/daemon"
	"github.com/jiamadi/acpcli/internal/providers"
	"github.com/jiamadi/acpcli/internal/session"
)

func socketPath(command *cli.Command, store session.Store) string {
	if path := command.Root().String("socket"); path != "" {
		return path
	}
	return filepath.Join(filepath.Dir(string(store)), "daemon.sock")
}

// serveDaemon starts the background daemon service.
// It translates CLI flags into daemon configuration: socket path, approval spec,
// history mode, and session options, then hands off to daemon.ServeBackends.
func serveDaemon(ctx context.Context, command *cli.Command) error {
	if err := checkArguments(command); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	closeLog, err := configureACPLog()
	if err != nil {
		return err
	}
	defer closeLog()

	store, err := openStore(command.Root().String("state-dir"))
	if err != nil {
		return err
	}
	approval, err := providers.ApprovalSpec(command.String("approval"), command.IsSet("approval"))
	if err != nil {
		return err
	}
	archive, err := archiveHistory(command)
	if err != nil {
		return err
	}
	return daemon.ServeBackends(ctx, socketPath(command, store), store, defaultBackend, command.String("prewarm"), approval, session.Options{Review: command.Bool("review"), Archive: archive})
}

// connectClient runs as the client stdio bridge to the daemon.
// Only explicitly set options are written into ClientOptions; unset fields fall back to daemon defaults.
func connectClient(ctx context.Context, command *cli.Command) error {
	if err := checkArguments(command); err != nil {
		return err
	}
	store, err := openStore(command.Root().String("state-dir"))
	if err != nil {
		return err
	}
	var options daemon.ClientOptions
	if command.IsSet("backend") {
		value := command.String("backend")
		options.Backend = &value
	}
	if command.IsSet("hide-tools") {
		value := command.String("hide-tools")
		options.HideTools = &value
	}
	if command.IsSet("review") {
		value := command.Bool("review")
		options.Review = &value
	}
	return daemon.Connect(ctx, socketPath(command, store), os.Stdin, os.Stdout, options)
}
