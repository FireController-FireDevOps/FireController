package backuphealth

import (
	"context"
	"sync"
	"time"
)

// ReadBudget is how long one health check or request waits for host reports.
const ReadBudget = 2 * time.Second

// Reads reads host report files without letting a stalled disk hold the
// caller. A file read can't be interrupted, so each path has at most one
// outstanding and later callers share it: stalls must not pile up readers.
type Reads[T any] struct {
	read    func(string) (T, error)
	mu      sync.Mutex
	pending map[string]*Read[T]
}

// Read is one file read, finished or still outstanding.
type Read[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func NewReads[T any](read func(string) (T, error)) *Reads[T] {
	return &Reads[T]{read: read, pending: map[string]*Read[T]{}}
}

// Start joins the outstanding read of path, or begins a new one.
func (r *Reads[T]) Start(path string) *Read[T] {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pending := r.pending[path]; pending != nil {
		return pending
	}
	read := &Read[T]{done: make(chan struct{})}
	r.pending[path] = read
	go func() {
		read.value, read.err = r.read(path)
		r.mu.Lock()
		delete(r.pending, path)
		r.mu.Unlock()
		close(read.done)
	}()
	return read
}

// Wait returns the result, or ctx's error when ctx ends first. A finished
// read keeps its result even after ctx has ended, because another report may
// have used up the shared budget.
func (r *Read[T]) Wait(ctx context.Context) (T, error) {
	select {
	case <-r.done:
		return r.value, r.err
	default:
	}
	select {
	case <-r.done:
		return r.value, r.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}
