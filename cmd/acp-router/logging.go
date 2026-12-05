package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
)

// openACPLog derives the project log directory from the executable path instead of Zed's current workspace.
// Because daemon and connect may be launched from different cwds, logs always go to logs/acpcli.log under the repository root.
func openACPLog() (*os.File, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate ACP executable: %w", err)
	}
	root := filepath.Dir(executable)
	if filepath.Base(root) == "bin" {
		root = filepath.Dir(root)
	}
	dir := filepath.Join(root, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create ACP log directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(dir, "acpcli.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("open ACP log: %w", err)
	}
	return file, nil
}

func configureACPLog() (func(), error) {
	logFile, err := openACPLog()
	if err != nil {
		return nil, err
	}
	previousOutput, previousFlags, previousPrefix := log.Writer(), log.Flags(), log.Prefix()

	log.SetOutput(logFile)
	log.SetFlags(log.LstdFlags)
	log.SetPrefix(fmt.Sprintf("acpcli[%d] ", os.Getpid()))
	return func() {
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
		_ = logFile.Close()
	}, nil
}
