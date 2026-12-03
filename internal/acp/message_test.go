package acp

import (
	"testing"
)

func TestAutoApproveResult(t *testing.T) {
	params := Raw(map[string]any{
		"options": []map[string]string{
			{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
			{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
			{"optionId": "allow-always", "name": "Always", "kind": "allow_always"},
		},
	})
	result, ok := AutoApproveResult(params)
	if !ok {
		t.Fatal("expected allow option to be selected")
	}
	outcome := Decode[Object](Decode[Object](result)["outcome"])
	if got := Decode[string](outcome["optionId"]); got != "allow" {
		t.Fatalf("optionId = %q, want first allow option", got)
	}

	noAllow := Raw(map[string]any{
		"options": []map[string]string{
			{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
		},
	})
	if _, ok := AutoApproveResult(noAllow); ok {
		t.Fatal("expected false when no allow-kind option is offered")
	}

	if _, ok := AutoApproveResult(Raw(map[string]string{"sessionId": "x"})); ok {
		t.Fatal("expected false when options are missing")
	}
}
