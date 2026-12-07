package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

type sessionRecord struct {
	ID       string        `json:"sessionId"`
	CWD      string        `json:"cwd"`
	Backend  string        `json:"backend"`
	NativeID string        `json:"nativeSessionId"`
	Handoff  *handoffState `json:"handoff,omitempty"`
}

type Store string

var sessionID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (store Store) load(id string) (record sessionRecord, err error) {
	if !sessionID.MatchString(id) {
		return record, fmt.Errorf("invalid session ID")
	}
	data, err := os.ReadFile(filepath.Join(string(store), id+".json"))
	if err != nil {
		return record, err
	}
	err = json.Unmarshal(data, &record)
	if err == nil && (record.ID != id || record.NativeID == "" || !filepath.IsAbs(record.CWD)) {
		err = fmt.Errorf("invalid session record")
	}
	return record, err
}

func (store Store) save(record sessionRecord) error {
	if err := os.MkdirAll(string(store), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(string(store), ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(record)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), filepath.Join(string(store), record.ID+".json"))
}

func (store Store) List() ([]sessionRecord, error) {
	records := []sessionRecord{}
	entries, err := os.ReadDir(string(store))
	if os.IsNotExist(err) {
		return records, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !sessionID.MatchString(id) {
			continue
		}
		record, err := store.load(id)
		if err != nil {
			return nil, err
		}
		record.Handoff = nil
		records = append(records, record)
	}
	return records, nil
}

// lock uses flock to guard a session record against concurrent writes from multiple frontends.
// The lock is kept even without an active backend connection because turn indices and handoff state are shared state.
func (store Store) lock(id string) (func(), error) {
	if store == "" {
		return func() {}, nil
	}
	if !sessionID.MatchString(id) {
		return nil, fmt.Errorf("invalid session ID")
	}
	dir := filepath.Join(string(store), ".locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, id), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("claim session %s: locked by another process (%w)", id, err)
		}
		return nil, fmt.Errorf("claim session %s: %w", id, err)
	}
	return func() { _ = file.Close() }, nil
}
