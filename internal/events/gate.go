package events

import "sync"

// Gate tells open event streams that who may read an owner's events has changed
// (#0201). A stream that is notified checks its access again before it delivers
// anything more.
type Gate struct {
	mu       sync.Mutex
	watchers map[int64]map[chan struct{}]struct{}
}

// NewGate returns an empty Gate.
func NewGate() *Gate { return &Gate{watchers: map[int64]map[chan struct{}]struct{}{}} }

// Watch returns a channel that holds a value after every Notify for owner, and
// a function that ends the watch.
func (g *Gate) Watch(owner int64) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.watchers[owner] == nil {
		g.watchers[owner] = map[chan struct{}]struct{}{}
	}
	g.watchers[owner][ch] = struct{}{}
	return ch, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.watchers[owner], ch)
		if len(g.watchers[owner]) == 0 {
			delete(g.watchers, owner)
		}
	}
}

// Notify marks every stream of owner. When it returns, no stream delivers
// another event before checking its access.
func (g *Gate) Notify(owner int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for ch := range g.watchers[owner] {
		select {
		case ch <- struct{}{}:
		default: // already marked
		}
	}
}
