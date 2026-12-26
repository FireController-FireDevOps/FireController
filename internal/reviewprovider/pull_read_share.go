package reviewprovider

import (
	"context"
	"sync"
	"time"
)

// A lifecycle observation reads a PR and, when CI is due, the CI candidate
// then reads the same PR again milliseconds later (about 6 requests/min of
// 304s on 11 Dec 2026). A context marked here hands the observation's PR
// response to the candidate's first read once, if it is at most
// sharedPullReadAge old. The candidate's branch-tip bracket and final PR read
// stay live.
const sharedPullReadAge = 10 * time.Second

type sharedPullRead struct {
	mu    sync.Mutex
	owner *GitHub
	path  string
	data  []byte
	at    time.Time
}

type sharedPullReadKey struct{}

// WithSharedPullRead lets one PR response in ctx serve the next CI
// candidate's first read of the same PR on the originating adapter.
func WithSharedPullRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedPullReadKey{}, &sharedPullRead{})
}

func (g *GitHub) rememberPullRead(ctx context.Context, path string, data []byte) {
	s, _ := ctx.Value(sharedPullReadKey{}).(*sharedPullRead)
	if s == nil {
		return
	}
	s.mu.Lock()
	s.owner, s.path, s.data, s.at = g, path, append([]byte(nil), data...), time.Now()
	s.mu.Unlock()
}

// takePullRead returns the remembered response for the same adapter and path once.
func (g *GitHub) takePullRead(ctx context.Context, path string) ([]byte, bool) {
	s, _ := ctx.Value(sharedPullReadKey{}).(*sharedPullRead)
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != g || s.path != path {
		return nil, false
	}
	data, age := s.data, time.Since(s.at)
	s.owner, s.path, s.data = nil, "", nil
	if data == nil || age < 0 || age > sharedPullReadAge {
		return nil, false
	}
	return data, true
}
