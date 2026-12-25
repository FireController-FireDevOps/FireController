package publicview

import (
	"sync"
	"time"
)

// answer is one page as visitors see it. Its fields are set before ready closes.
type answer struct {
	ready chan struct{}
	body  []byte
	err   error
	at    time.Time
	done  bool
}

// copies keeps each page for a short while, so that any number of visitors
// costs the service one read.
type copies struct {
	now   func() time.Time
	mu    sync.Mutex
	items map[string]*answer
	size  int
}

// claim returns the page's copy, and whether the caller has to read it.
func (c *copies) claim(key string) (*answer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kept := c.items[key]; kept != nil && (!kept.done || c.now().Sub(kept.at) < copyAge) {
		return kept, false
	}
	c.drop(key)
	c.sweep()
	fresh := &answer{ready: make(chan struct{})}
	c.items[key] = fresh
	return fresh, true
}

func (c *copies) finish(key string, kept *answer, body []byte, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept.body, kept.err, kept.at, kept.done = body, err, c.now(), true
	c.size += len(body)
	if err != nil {
		c.drop(key) // The next visitor tries again.
	}
	c.sweep()
	close(kept.ready)
}

func (c *copies) drop(key string) {
	if kept := c.items[key]; kept != nil {
		c.size -= len(kept.body)
		delete(c.items, key)
	}
}

// sweep drops old copies, and all finished ones when there are too many.
func (c *copies) sweep() {
	if len(c.items) < copyLimit && c.size < copyBytes {
		return
	}
	for _, all := range []bool{false, true} {
		for key, kept := range c.items {
			if kept.done && (all || c.now().Sub(kept.at) >= copyAge) {
				c.drop(key)
			}
		}
		if len(c.items) < copyLimit && c.size < copyBytes {
			return
		}
	}
}
