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

	"github.com/jiamadi/acpcli/internal/session"
)

func main() {
	// CLI entry point: global flags and subcommands are wired in newCommand.
	// Top-level startup failures exit with Fatal so callers like Zed detect config errors via exit status.
	log.SetFlags(0)
	if err := newCommand().Run(context.Background(), compatibleArgs(os.Args)); err != nil {
		log.Fatal(err)
	}
}

const defaultBackend = "claude"

func newCommand() *cli.Command {
	return &cli.Command{
		Name:  "acp-router",
		Usage: "ACP Router for agent backends and local sessions",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "socket", Sources: cli.EnvVars("ACPCLI_SOCKET"), Usage: "Local daemon socket path"},
			&cli.StringFlag{Name: "state-dir", Sources: cli.EnvVars("ACPCLI_STATE_DIR"), Usage: "Session registry directory"},
		},
		Commands: []*cli.Command{
			{
				Name:   "daemon",
				Usage:  "Run a shared ACP service on a local Unix socket",
				Action: serveDaemon,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "approval", Value: "full", Sources: cli.EnvVars("ACPCLI_APPROVAL"), Usage: "Approval level: ask, edit, or full (全部授权). One level for every backend, or per backend as antigravity=full,cursor=ask"},
					&cli.StringFlag{Name: "history", Value: "reference", Sources: cli.EnvVars("ACPCLI_HISTORY"), Usage: "Session history storage: reference or archive"},
					&cli.StringFlag{Name: "prewarm", Value: "codex,cursor,antigravity,workbuddy", Usage: "Comma-separated backends to initialize and open an empty session on"},
					&cli.BoolFlag{Name: "review", Usage: "Use isolated Review workspaces and send text changes back to the ACP client"},
				},
			},
			{
				Name:   "connect",
				Usage:  "Bridge stdin/stdout to the shared ACP service",
				Action: connectClient,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "backend", Value: defaultBackend, Usage: "Default backend for new sessions"},
					&cli.StringFlag{Name: "hide-tools", Sources: cli.EnvVars("ACPCLI_HIDE_TOOLS"), Usage: "Comma-separated ACP tool kinds to hide from the client (empty shows all): " + strings.Join(session.ToolKinds, ", ")},
					&cli.BoolFlag{Name: "review", Usage: "Override Review mode for this connection"},
				},
			},
			{
				Name:  "session",
				Usage: "Inspect the local session registry",
				Commands: []*cli.Command{
					{
						Name:   "list",
						Usage:  "List saved sessions as JSON",
						Action: listSessions,
					},
				},
			},
		},
	}
}

func archiveHistory(command *cli.Command) (bool, error) {
	switch mode := command.String("history"); mode {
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

// compatibleArgs accepts single-dash flags used in legacy Zed settings (such as -backend).
// It rewrites flags equivalently without changing semantics and stops after --.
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
		case "-backend", "-state-dir", "-approval", "--backend", "--state-dir", "--approval", "--hide-tools":
			if !hasValue {
				i++
			}
		}
	}
	return result
}
