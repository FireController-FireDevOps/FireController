package main

import (
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// How often the helper sends a reading: often enough while the computer is
// short to see it recover, and rarely otherwise.
const (
	computerEvery      = time.Minute
	computerEveryTight = 15 * time.Second
	// Between readings it looks at the stall alone, which costs almost nothing.
	// On 24 Dec 2026 a PC went from 1% to 13% stalled in 20 seconds and then
	// froze, so a rising stall can't wait for the next minute.
	computerPeek = 5 * time.Second
	risingStall  = 5 // percent of the last 10 seconds
)

var errNoReading = errors.New("this system gives no memory reading")

// computerSample is one reading, with each group's running count of limit hits.
type computerSample struct {
	reading computers.Reading
	hits    map[string]int64
}

// computerSource takes readings. rising reports a stall that has just begun.
type computerSource interface {
	read() (computerSample, error)
	rising() bool
}
