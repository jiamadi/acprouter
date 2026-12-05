package providers

import (
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/jiamadi/acpcli/internal/backend"
)

const (
	skipPermissionsEnv     = "ACPCLI_SKIP_PERMISSIONS"
	skipPermissionsAliasEv = "ACPCLI_ANTIGRAVITY_SKIP_PERMISSIONS"
)

// ApprovalSpec resolves the effective approval level specification.
// Precedence: explicit --approval > ACPCLI_APPROVAL > legacy ACPCLI_SKIP_PERMISSIONS
// (and its Antigravity alias, where false maps to ask and true maps to full); defaults to full.
func ApprovalSpec(spec string, explicit bool) (string, error) {
	if explicit {
		return spec, nil
	}
	for _, key := range []string{skipPermissionsEnv, skipPermissionsAliasEv} {
		value, ok := os.LookupEnv(key)
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		enabled, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return "", fmt.Errorf("%s must be a boolean (true/false): %w", key, err)
		}
		if enabled {
			return backend.ApprovalFull, nil
		}
		return backend.ApprovalAsk, nil
	}
	return backend.ApprovalFull, nil
}

// LogApprovals logs the effective approval policy per backend to aid troubleshooting permission prompts.
func LogApprovals(list []backend.Definition) {
	for _, def := range list {
		if def.Approval.Level == "" {
			continue
		}
		log.Printf("approval backend=%s level=%s auto=%t mode=%s", def.ID, def.Approval.Level, def.Approval.Auto, def.Approval.Mode)
	}
}

// applyApproval selects an approval level for each backend.
// A single level applies to all backends; id=level overrides individual backends (agy aliases antigravity).
// When ACPCLI_*_COMMAND is set explicitly, user command flags are preserved while mode and auto-approve still apply.
func applyApproval(list []backend.Definition, spec string, explicitCommand map[string]bool) ([]backend.Definition, error) {
	levels, err := parseApproval(spec, list)
	if err != nil {
		return nil, err
	}
	for i := range list {
		level := levels[list[i].ID]
		chosen := list[i].Approvals[level]
		if level == backend.ApprovalAsk {
			chosen = backend.Approval{}
		}
		if level == backend.ApprovalFull {
			chosen.Auto = true
		}
		chosen.Level = level
		if !explicitCommand[list[i].ID] {
			list[i].Command = appendArgs(list[i].Command, chosen.Args)
		}
		chosen.Args = nil
		list[i].Approval = chosen
	}
	return list, nil
}

func parseApproval(spec string, list []backend.Definition) (map[string]string, error) {
	known := map[string]bool{}
	levels := map[string]string{}
	for _, def := range list {
		known[def.ID] = true
		levels[def.ID] = backend.ApprovalFull
	}
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return levels, nil
	}
	parts := strings.Split(spec, ",")
	if !strings.Contains(spec, "=") {
		if len(parts) != 1 {
			return nil, fmt.Errorf("approval %q must be one level or id=level pairs", spec)
		}
		level, err := normalizeLevel(parts[0])
		if err != nil {
			return nil, err
		}
		for id := range levels {
			levels[id] = level
		}
		return levels, nil
	}
	for _, part := range parts {
		id, raw, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("approval %q must be id=level pairs", spec)
		}
		id = strings.TrimSpace(id)
		if id == "agy" {
			id = "antigravity"
		}
		if !known[id] {
			return nil, fmt.Errorf("unknown approval backend %q", id)
		}
		level, err := normalizeLevel(raw)
		if err != nil {
			return nil, err
		}
		levels[id] = level
	}
	return levels, nil
}

func normalizeLevel(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ask", "default", "prompt", "询问":
		return backend.ApprovalAsk, nil
	case "edit", "accept-edits", "auto-edit", "自动编辑":
		return backend.ApprovalEdit, nil
	case "full", "yolo", "全部授权":
		return backend.ApprovalFull, nil
	default:
		return "", fmt.Errorf("unknown approval level %q (ask, edit, or full)", strings.TrimSpace(raw))
	}
}

func appendArgs(command, extra []string) []string {
	for _, arg := range extra {
		if arg != "" && !slices.Contains(command, arg) {
			command = append(command, arg)
		}
	}
	return command
}
