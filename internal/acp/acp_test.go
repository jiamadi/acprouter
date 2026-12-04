package acp_test

import (
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
)

func TestAutoApproveResult(t *testing.T) {
	params := acp.Raw(map[string]any{
		"options": []map[string]string{
			{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
			{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
			{"optionId": "allow-always", "name": "Always", "kind": "allow_always"},
		},
	})
	result, ok := acp.AutoApproveResult(params)
	if !ok {
		t.Fatal("expected allow option to be selected")
	}
	outcome := acp.Decode[acp.Object](acp.Decode[acp.Object](result)["outcome"])
	if got := acp.Decode[string](outcome["optionId"]); got != "allow" {
		t.Fatalf("optionId = %q, want first allow option", got)
	}

	noAllow := acp.Raw(map[string]any{
		"options": []map[string]string{
			{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
		},
	})
	if _, ok := acp.AutoApproveResult(noAllow); ok {
		t.Fatal("expected false when no allow-kind option is offered")
	}

	if _, ok := acp.AutoApproveResult(acp.Raw(map[string]string{"sessionId": "x"})); ok {
		t.Fatal("expected false when options are missing")
	}
}
