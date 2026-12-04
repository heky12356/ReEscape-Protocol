package state

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type delayedSnapshotStore struct {
	first   chan struct{}
	release chan struct{}
	saves   atomic.Int32
	mu      sync.Mutex
	data    string
}

func (s *delayedSnapshotStore) Load(string) ([]byte, error) { return nil, nil }
func (s *delayedSnapshotStore) Save(_ string, data []byte) error {
	if s.saves.Add(1) == 1 {
		close(s.first)
		<-s.release
	}
	s.mu.Lock()
	s.data = string(data)
	s.mu.Unlock()
	return nil
}

func TestConcurrentFlushCannotOverwriteNewerHistoryWithOldSnapshot(t *testing.T) {
	store := &delayedSnapshotStore{first: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(store.release) }) }
	defer unblock()
	sm := &StateManager{sessions: map[string]*Session{"private:1": {ID: "private:1", Summary: "old"}}, store: store}
	done := make(chan error, 2)
	go func() { done <- sm.Flush() }()
	<-store.first
	sm.mu.Lock()
	sm.sessions["private:1"].Summary = "new"
	sm.mu.Unlock()
	started := make(chan struct{})
	go func() { close(started); done <- sm.Flush() }()
	<-started
	// An old flush is stalled immediately before storage. The second flush must
	// not overtake it, even though ordinary in-memory changes remain available.
	select {
	case <-done:
		t.Fatal("new snapshot overtook the stalled old snapshot")
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("flush did not finish")
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if !strings.Contains(store.data, `"summary": "new"`) {
		t.Fatalf("newer state overwritten: %s", store.data)
	}
}
