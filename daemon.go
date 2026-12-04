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

	root := command.Root()
	store, err := openStore(root.String("state-dir"))
	if err != nil {
		return err
	}
	approval, err := providers.ApprovalSpec(root.String("approval"), root.IsSet("approval"))
	if err != nil {
		return err
	}
	archive, err := archiveHistory(command)
	if err != nil {
		return err
	}
	hidden, err := session.ParseToolKinds(root.String("hide-tools"))
	if err != nil {
		return err
	}
	return daemon.ServeBackends(ctx, socketPath(command, store), store, root.String("backend"), command.String("prewarm"), approval, session.Options{Review: command.Bool("review"), Archive: archive, HideTools: hidden})
}

func connectDaemon(ctx context.Context, command *cli.Command) error {
	if err := checkArguments(command); err != nil {
		return err
	}
	store, err := openStore(command.Root().String("state-dir"))
	if err != nil {
		return err
	}
	root := command.Root()
	var options daemon.ClientOptions
	if root.IsSet("backend") {
		value := root.String("backend")
		options.Backend = &value
	}
	if root.IsSet("hide-tools") {
		value := root.String("hide-tools")
		options.HideTools = &value
	}
	if command.IsSet("review") {
		value := command.Bool("review")
		options.Review = &value
	}
	return daemon.Connect(ctx, socketPath(command, store), os.Stdin, os.Stdout, options)
}
