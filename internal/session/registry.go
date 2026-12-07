package session

import (
	"context"
	"sync"
)

// Registry coordinates active session ownership across client connections in the same process.
// When a reconnecting client loads a session still claimed by an earlier connection,
// Registry detaches the previous owner and waits for its backends and file lock to close before proceeding.
type Registry struct {
	mu      sync.Mutex
	entries map[string]*sessionClaim
}

type sessionClaim struct {
	owner *session
	done  chan struct{}
}

func (reg *Registry) acquire(ctx context.Context, id string, next *session) (func(), error) {
	if reg == nil {
		return func() {}, nil
	}
	for {
		reg.mu.Lock()
		if reg.entries == nil {
			reg.entries = make(map[string]*sessionClaim)
		}
		existing := reg.entries[id]
		if existing == nil {
			claim := &sessionClaim{owner: next, done: make(chan struct{})}
			reg.entries[id] = claim
			reg.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					reg.mu.Lock()
					if reg.entries[id] == claim {
						delete(reg.entries, id)
					}
					reg.mu.Unlock()
					close(claim.done)
				})
			}, nil
		}
		reg.mu.Unlock()

		existing.owner.detach()
		select {
		case <-existing.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
