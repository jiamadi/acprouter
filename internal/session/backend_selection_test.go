package session

import (
	"context"
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

func TestSelectWarmBackendKeepsNativeBinding(t *testing.T) {
	router := &router{store: Store(t.TempDir()), options: Options{KeepBackendsWarm: true}}
	s := &session{router: router, id: "0123456789abcdef0123456789abcdef", params: acp.Object{"cwd": acp.Raw(t.TempDir())}}
	closed := 0
	cursor := &backend.Definition{ID: "cursor"}
	first := &connection{spec: cursor, nativeID: "cursor-native", ctx: context.Background(), close: func() { closed++ }}
	second := &connection{spec: &backend.Definition{ID: "antigravity"}, nativeID: "agy-native", ctx: context.Background(), close: func() { closed++ }}
	first.configSnapshot = acp.Raw([]string{"cursor-config"})
	s.activateBackend(first)
	s.activateBackend(second)
	result, err := s.selectBackend(cursor, nil)
	if err != nil || s.backend != first || string(result["configOptions"]) != string(first.configSnapshot) || closed != 0 {
		t.Fatalf("warm selection did not reuse the first connection: %s, %+v", result["configOptions"], err)
	}
	record, storeErr := router.store.load(s.id)
	if storeErr != nil || record.Backend != "cursor" || record.NativeID != "cursor-native" {
		t.Fatalf("wrong restored binding: %+v, %v", record, storeErr)
	}
	s.closeBackends()
	if closed != 2 {
		t.Fatalf("closed %d connections, want 2", closed)
	}
}
