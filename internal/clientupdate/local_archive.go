package clientupdate

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
)

func stageLocalArchive(ctx context.Context, from, to, expectedDigest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err := openLocalArchive(from)
	if err != nil {
		return err
	}
	defer source.Close()
	return stageOpenedLocalArchive(ctx, source, to, expectedDigest)
}

// stageOpenedLocalArchive authenticates the exact private staged bytes rather
// than reopening the source path. Bound compressed bytes even if the regular
// file is concurrently extended; cancellation is checked between copy reads.
func stageOpenedLocalArchive(ctx context.Context, source *os.File, to, expectedDigest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := source.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > clientbundlemodel.MaxArchiveBytes {
		return errors.New("the local bundle must be a nonempty regular file within the compressed bundle size limit")
	}
	file, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		_ = file.Close()
		if !complete {
			_ = os.Remove(to)
		}
	}()
	n, err := io.Copy(file, io.LimitReader(localArchiveReader{ctx: ctx, reader: source}, clientbundlemodel.MaxArchiveBytes+1))
	if err != nil {
		return err
	}
	if n < 1 || n > clientbundlemodel.MaxArchiveBytes {
		return errors.New("the local bundle is outside the compressed bundle size limit")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if digest, err := fileDigest(to); err != nil {
		return err
	} else if digest != expectedDigest {
		return errors.New("the bundle does not match the given SHA-256")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	complete = true
	return nil
}

type localArchiveReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r localArchiveReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
