//go:build !linux

package main

import "context"

func watchClaudeUsage(context.Context, string) {}

func claudeStatusLine(string) {}

type noComputer struct{}

func (noComputer) read() (computerSample, error) { return computerSample{}, errNoReading }
func (noComputer) rising() bool                  { return false }

func sampleComputer(string) computerSource { return noComputer{} }
