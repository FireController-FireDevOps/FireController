//go:build race

package core

// raceEnabled scales slow synthetic tests down under the race detector.
const raceEnabled = true
