package session

import (
	"path/filepath"
	"testing"
)

func TestSessionStoreSurvivesReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	record := sessionRecord{
		ID:  "0123456789abcdef0123456789abcdef",
		CWD: t.TempDir(), Backend: "codex", NativeID: "native",
	}
	if err := Store(dir).save(record); err != nil {
		t.Fatal(err)
	}
	fresh := Store(dir)
	records, err := fresh.List()
	if err != nil || len(records) != 1 || records[0] != record {
		t.Fatalf("list after reopen: %+v, %v", records, err)
	}
	if _, err := fresh.load("../unrelated"); err == nil {
		t.Fatal("accepted an invalid session ID")
	}
	record.Backend, record.NativeID = "cursor", "cursor-native"
	if err := fresh.save(record); err != nil {
		t.Fatal(err)
	}
	got, err := fresh.load(record.ID)
	if err != nil || got != record {
		t.Fatalf("updated binding: %+v, %v", got, err)
	}
}
