package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/jiamadi/acpcli/internal/providers"
	"github.com/jiamadi/acpcli/internal/session"
)

func main() {
	// Entry for the CLI; flags and subcommands are wired in newCommand.
	// Fatal exits are intentional for top-level startup failures.
	log.SetFlags(0)
	if err := newCommand().Run(context.Background(), compatibleArgs(os.Args)); err != nil {
		log.Fatal(err)
	}
}

func newCommand() *cli.Command {
	return &cli.Command{
		Name:  "acpcli",
		Usage: "Run the ACP proxy over stdio or inspect local sessions",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "socket", Sources: cli.EnvVars("ACPCLI_SOCKET"), Usage: "Local daemon socket path"},
			&cli.BoolFlag{Name: "keep-backends-warm", Usage: "Keep previously selected backends alive until the session closes"},
			&cli.StringFlag{Name: "backend", Value: "claude", Usage: "Default backend for new sessions"},
			&cli.StringFlag{Name: "approval", Value: "full", Sources: cli.EnvVars("ACPCLI_APPROVAL"), Usage: "Approval level: ask, edit, or full (全部授权). One level for every backend, or per backend as antigravity=full,cursor=ask"},
			&cli.StringFlag{Name: "history", Value: "reference", Sources: cli.EnvVars("ACPCLI_HISTORY"), Usage: "Session history storage: reference or archive"},
			&cli.StringFlag{Name: "state-dir", Sources: cli.EnvVars("ACPCLI_STATE_DIR"), Usage: "Session registry directory"},
		},
		Action: serveACP,
		Commands: []*cli.Command{
			{Name: "daemon", Usage: "Run a shared ACP service on a local Unix socket", Action: serveDaemon,
				Flags: []cli.Flag{&cli.StringFlag{Name: "prewarm", Value: "codex,cursor,antigravity", Usage: "Comma-separated backends to initialize and open an empty session on"}}},
			{Name: "connect", Usage: "Bridge stdin/stdout to the shared ACP service", Action: connectDaemon},
			{
				Name:  "session",
				Usage: "Inspect the local session registry",
				Commands: []*cli.Command{{
					Name:   "list",
					Usage:  "List saved sessions as JSON",
					Action: listSessions,
				}},
			}},
	}
}

func serveACP(ctx context.Context, command *cli.Command) error {
	if err := checkArguments(command); err != nil {
		return err
	}
	closeLog, err := configureACPLog()
	if err != nil {
		return err
	}
	defer closeLog()
	store, err := openStore(command.String("state-dir"))
	if err != nil {
		return err
	}
	approval, err := providers.ApprovalSpec(command.String("approval"), command.IsSet("approval"))
	if err != nil {
		return err
	}
	definitions, err := providers.Configured(approval)
	if err != nil {
		return err
	}
	providers.LogApprovals(definitions)
	archive, err := archiveHistory(command)
	if err != nil {
		return err
	}
	return session.Serve(ctx, os.Stdin, os.Stdout, definitions, command.String("backend"), store, session.Options{KeepBackendsWarm: command.Bool("keep-backends-warm"), Archive: archive})
}

func archiveHistory(command *cli.Command) (bool, error) {
	switch mode := command.Root().String("history"); mode {
	case "reference":
		return false, nil
	case "archive":
		return true, nil
	default:
		return false, fmt.Errorf("unknown history mode %q", mode)
	}
}

func checkArguments(command *cli.Command) error {
	if command.Args().Len() != 0 {
		return fmt.Errorf("unexpected argument %q", command.Args().First())
	}
	return nil
}

func listSessions(_ context.Context, command *cli.Command) error {
	if command.Args().Len() != 0 {
		return fmt.Errorf("unexpected argument %q", command.Args().First())
	}
	store, err := openStore(command.Root().String("state-dir"))
	if err != nil {
		return err
	}
	records, err := store.List()
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(records)
}

func openStore(dir string) (session.Store, error) {
	if dir == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(root, "acpcli", "sessions")
	}
	return session.Store(dir), nil
}

// compatibleArgs accepts the single-dash flags used in existing Zed settings.
func compatibleArgs(args []string) []string {
	result := append([]string(nil), args...)
	for i := 1; i < len(result); i++ {
		if result[i] == "--" {
			break
		}
		name, _, hasValue := strings.Cut(result[i], "=")
		switch name {
		case "-backend", "-state-dir", "-approval", "-help":
			result[i] = "-" + result[i]
		}
		switch name {
		case "-backend", "-state-dir", "-approval", "--backend", "--state-dir", "--approval":
			if !hasValue {
				i++
			}
		}
	}
	return result
}
