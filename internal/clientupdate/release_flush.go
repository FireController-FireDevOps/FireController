package clientupdate

import (
	"context"
	"io/fs"
	"log"
	"os"
)

// syncRelease asks the OS to flush the staged release's own regular files,
// rather than dirty buffers for unrelated installations or the whole machine.
// This is best effort, not a power-loss guarantee. A cancelled update must not
// publish the release; an individual file flush itself is an OS call.
func syncRelease(ctx context.Context, source string) error {
	return syncReleaseWith(ctx, source, syncStagedFile)
}

func syncReleaseWith(ctx context.Context, source string, flush func(*os.Root, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		log.Printf("client update: staged release flush unavailable: %v", err)
		return ctx.Err()
	}
	defer root.Close()
	var firstError error
	remember := func(err error) {
		if firstError == nil {
			firstError = err
		}
	}
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if cancelled := ctx.Err(); cancelled != nil {
			return cancelled
		}
		if err != nil {
			remember(err)
			return nil
		}
		// Never walk or open a symlink. The Root also confines a later
		// open to the staged tree if a component changes after inspection.
		if entry.Type().IsRegular() {
			if err := flush(root, path); err != nil {
				remember(err)
			}
		}
		return ctx.Err()
	})
	if err != nil && ctx.Err() == nil {
		remember(err)
	}
	if firstError != nil {
		log.Printf("client update: staged release flush incomplete: %v", firstError)
	}
	return ctx.Err()
}
