//go:build !linux

package core

import (
	"context"
	"os"
)

func writeOut(context.Context, *os.File) (stop func() error) { return func() error { return nil } }

// DropCached gives back the memory that caches a file's written pages, where
// the system offers that.
func DropCached(*os.File) {}

// UncachedReader reads a file; other systems keep their own cache policy.
type UncachedReader struct{ File *os.File }

func (r *UncachedReader) Read(p []byte) (int, error) { return r.File.Read(p) }
