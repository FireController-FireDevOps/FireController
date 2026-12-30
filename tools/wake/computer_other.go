//go:build !linux

package main

import (
	"context"
	"errors"
	"time"
)

func editResets(string, []string, time.Time) error {
	return errors.New("usage reset settings require the Linux or WSL wake helper")
}

func watchClaudeUsage(context.Context, string) {}

func claudeStatusLine(string) {}

type noComputer struct{}

func (noComputer) read() (computerSample, error) { return computerSample{}, errNoReading }
func (noComputer) rising() bool                  { return false }

func sampleComputer(string) computerSource { return noComputer{} }

func replacedClaudeProcess(claudeRegistration) bool { return false }
