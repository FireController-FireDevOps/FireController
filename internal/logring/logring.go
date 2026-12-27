// Package logring keeps the daemon's most recent log lines in memory so a
// fault report can quote the lines that match it. It is process-local and
// bounded; a restart empties it. Lines are kept as written.
package logring

import (
	"bytes"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	capacity = 4096
	maxLine  = 600
)

type entry struct {
	at   time.Time
	line string
}

// Ring is an io.Writer that keeps the last lines written to it.
type Ring struct {
	mu         sync.Mutex
	entries    [capacity]entry
	next       int
	full       bool
	partial    []byte
	discarding bool
	now        func() time.Time
}

// Default receives the daemon's standard log output.
var Default = &Ring{now: time.Now}

func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := p
	for len(data) != 0 {
		i := bytes.IndexByte(data, '\n')
		if r.discarding {
			if i < 0 {
				break
			}
			// The clipped prefix is already recorded. Discard through its newline.
			r.discarding = false
			data = data[i+1:]
			continue
		}
		remaining := maxLine - len(r.partial)
		if i < 0 {
			if len(data) > remaining {
				if len(r.partial) == 0 {
					r.add(data, true)
				} else {
					r.partial = append(r.partial, data[:remaining]...)
					r.add(r.partial, true)
				}
				r.partial = nil
				r.discarding = true
			} else {
				r.partial = append(r.partial, data...)
			}
			break
		}
		if len(r.partial) == 0 {
			r.add(data[:i], i > maxLine)
		} else {
			r.partial = append(r.partial, data[:min(i, remaining)]...)
			r.add(r.partial, i > remaining)
			r.partial = nil
		}
		data = data[i+1:]
	}
	return len(p), nil
}

func (r *Ring) add(data []byte, clipped bool) {
	// Clip before copying so a short entry cannot retain an entire long line.
	data = data[:min(len(data), maxLine)]
	if clipped && len(data) != 0 {
		// Back up only over an incomplete trailing rune in the clipped
		// prefix. Leave complete runes and unrelated invalid bytes as written.
		start := len(data) - 1
		for start > 0 && len(data)-start < utf8.UTFMax && !utf8.RuneStart(data[start]) {
			start--
		}
		if !utf8.FullRune(data[start:]) {
			data = data[:start]
		}
	}
	line := string(data)
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	r.entries[r.next] = entry{now().UTC(), line}
	r.next = (r.next + 1) % capacity
	r.full = r.full || r.next == 0
}

// Match returns, oldest first, at most limit lines written since the given
// time that contain any of the needles. Empty needles are ignored.
func (r *Ring) Match(since time.Time, limit int, needles ...string) []string {
	var use []string
	for _, n := range needles {
		if n != "" {
			use = append(use, n)
		}
	}
	if len(use) == 0 || limit <= 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	count := r.next
	if r.full {
		count = capacity
	}
	var newest []string
	for i := 0; i < count && len(newest) < limit; i++ {
		e := r.entries[(r.next-1-i+capacity)%capacity]
		if e.at.Before(since) {
			// Wall-clock adjustments can leave recent timestamps behind older ones.
			continue
		}
		for _, n := range use {
			if strings.Contains(e.line, n) {
				newest = append(newest, e.line)
				break
			}
		}
	}
	for i, j := 0, len(newest)-1; i < j; i, j = i+1, j-1 {
		newest[i], newest[j] = newest[j], newest[i]
	}
	return newest
}
