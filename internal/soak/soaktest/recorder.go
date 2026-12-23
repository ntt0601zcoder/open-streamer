package soaktest

import (
	"slices"
	"sync"
)

// Recorder is a list that several goroutines may add to: what a fake was
// given, in order. Its zero value is empty and ready.
type Recorder[T any] struct {
	mu   sync.Mutex
	list []T
}

// Record adds v.
func (r *Recorder[T]) Record(v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, v)
}

// All returns a copy of what was recorded, in order.
func (r *Recorder[T]) All() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}
