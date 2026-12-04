package providers_test

import (
	"os"
	"strings"
	"testing"

	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/providers"
)

func TestConfiguredFullApproval(t *testing.T) {
	unsetApprovalEnv(t)
	list, err := providers.Configured("full")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]backend.Definition{}
	for _, def := range list {
		got[def.ID] = def
	}
	if cmd := strings.Join(got["antigravity"].Command, " "); cmd != "agy acp --dangerously-skip-permissions" || !got["antigravity"].Approval.Auto {
		t.Fatalf("antigravity full = %q auto=%t", cmd, got["antigravity"].Approval.Auto)
	}
	if cmd := strings.Join(got["cursor"].Command, " "); cmd != "agent acp --force --trust" {
		t.Fatalf("cursor full = %q", cmd)
	}
	if got["codex"].Approval.Mode != "agent-full-access" || len(got["codex"].Command) != 0 {
		t.Fatalf("codex full = %+v command=%v", got["codex"].Approval, got["codex"].Command)
	}
	if got["claude"].Approval.Mode != "bypassPermissions" || !got["claude"].Approval.Auto {
		t.Fatalf("claude full = %+v", got["claude"].Approval)
	}
}

func TestConfiguredPerBackendApproval(t *testing.T) {
	unsetApprovalEnv(t)
	list, err := providers.Configured("agy=全部授权,cursor=ask,codex=edit")
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range list {
		switch def.ID {
		case "antigravity":
			if !def.Approval.Auto || !strings.Contains(strings.Join(def.Command, " "), "--dangerously-skip-permissions") {
				t.Fatalf("agy alias was not full: %+v %v", def.Approval, def.Command)
			}
		case "cursor":
			if def.Approval.Level != backend.ApprovalAsk || strings.Join(def.Command, " ") != "agent acp" {
				t.Fatalf("cursor ask = %+v %v", def.Approval, def.Command)
			}
		case "codex":
			if def.Approval.Mode != "agent" || def.Approval.Auto {
				t.Fatalf("codex edit = %+v", def.Approval)
			}
		case "claude":
			if def.Approval.Level != backend.ApprovalFull {
				t.Fatalf("unspecified backend = %s, want full", def.Approval.Level)
			}
		}
	}
}

func TestConfiguredExplicitCommandSkipsArgs(t *testing.T) {
	unsetApprovalEnv(t)
	t.Setenv("ACPCLI_ANTIGRAVITY_COMMAND", `["agy","acp"]`)
	list, err := providers.Configured("full")
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range list {
		if def.ID != "antigravity" {
			continue
		}
		if strings.Join(def.Command, " ") != "agy acp" || !def.Approval.Auto {
			t.Fatalf("explicit command = %v auto=%t", def.Command, def.Approval.Auto)
		}
	}
}

func TestConfiguredRejectsUnknownApproval(t *testing.T) {
	unsetApprovalEnv(t)
	if _, err := providers.Configured("yolo-please"); err == nil {
		t.Fatal("expected unknown level to fail")
	}
	if _, err := providers.Configured("missing=full"); err == nil {
		t.Fatal("expected unknown backend to fail")
	}
}

func unsetApprovalEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"ACPCLI_CLAUDE_COMMAND", "ACPCLI_CODEX_COMMAND", "ACPCLI_CURSOR_COMMAND", "ACPCLI_ANTIGRAVITY_COMMAND",
	} {
		value, ok := os.LookupEnv(key)
		if !ok {
			continue
		}
		os.Unsetenv(key)
		t.Cleanup(func() { _ = os.Setenv(key, value) })
	}
}

func TestApprovalSpecPrecedence(t *testing.T) {
	t.Setenv("ACPCLI_SKIP_PERMISSIONS", "false")
	t.Setenv("ACPCLI_ANTIGRAVITY_SKIP_PERMISSIONS", "")
	if got, err := providers.ApprovalSpec("full", false); err != nil || got != backend.ApprovalAsk {
		t.Fatalf("legacy false = %q, %v; want ask", got, err)
	}
	if got, err := providers.ApprovalSpec("edit", true); err != nil || got != "edit" {
		t.Fatalf("explicit flag = %q, %v; want edit", got, err)
	}
	t.Setenv("ACPCLI_SKIP_PERMISSIONS", "maybe")
	if _, err := providers.ApprovalSpec("full", false); err == nil {
		t.Fatal("invalid boolean was accepted")
	}
	os.Unsetenv("ACPCLI_SKIP_PERMISSIONS")
	if got, err := providers.ApprovalSpec("full", false); err != nil || got != backend.ApprovalFull {
		t.Fatalf("default = %q, %v; want full", got, err)
	}
}
