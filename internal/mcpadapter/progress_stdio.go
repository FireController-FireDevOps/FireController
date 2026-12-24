package mcpadapter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"time"
)

// Progress is optional. An active pipe write in the SDK does not observe
// cancellation, so bound actual I/O rather than only the notification context.
const stdioProgressWriteBudget = time.Second

type progressStdioWriter struct {
	writer         io.Writer
	progressWriter io.Writer
	tryProgress    func([]byte) (int, error)
	mu             sync.Mutex
	poison         error
}

// Select a genuinely deadline-capable progress stream before the SDK starts.
// Ordinary responses always retain the supplied stdout. A reopened pipe has
// its own file description and nonblocking flag, and is used only for progress.
func newProgressStdioWriter(stdout io.Writer) (*progressStdioWriter, func()) {
	w := &progressStdioWriter{writer: stdout}
	if output, ok := stdout.(*os.File); ok {
		if errors.Is(output.SetWriteDeadline(time.Time{}), os.ErrNoDeadline) {
			if reopened := reopenProgressPipe(output); reopened != nil {
				w.progressWriter = reopened
				return w, func() { _ = reopened.Close() }
			}
			w.tryProgress = socketProgressSender(output)
		}
	}
	return w, func() {}
}

func (w *progressStdioWriter) Close() error { return nil }

func isProgressFrame(data []byte) bool {
	var msg struct {
		Version string          `json:"jsonrpc"`
		Method  string          `json:"method"`
		ID      json.RawMessage `json:"id"`
	}
	// The SDK writes individual newline-delimited server messages, not
	// fragments. Never treat a result or a request sharing this name as progress.
	return json.Unmarshal(data, &msg) == nil && msg.Version == "2.0" &&
		msg.Method == "notifications/progress" && msg.ID == nil
}

func (w *progressStdioWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.poison != nil {
		return 0, w.poison
	}
	if !isProgressFrame(data) {
		return w.writer.Write(data)
	}
	if w.tryProgress != nil {
		n, err := w.tryProgress(data)
		return w.finishProgress(data, n, err)
	}
	progressWriter := w.progressWriter
	if progressWriter == nil {
		progressWriter = w.writer
	}
	d, ok := progressWriter.(interface{ SetWriteDeadline(time.Time) error })
	if !ok {
		return len(data), nil // No way to bound this optional notification.
	}
	if err := d.SetWriteDeadline(time.Now().Add(stdioProgressWriteBudget)); err != nil {
		if errors.Is(err, os.ErrNoDeadline) {
			return len(data), nil
		}
		w.poison = err
		return 0, err
	}
	n, err := progressWriter.Write(data)
	reset := d.SetWriteDeadline(time.Time{})
	if reset != nil {
		w.poison = reset
		return n, reset
	}
	return w.finishProgress(data, n, err)
}

func (w *progressStdioWriter) finishProgress(data []byte, n int, err error) (int, error) {
	if n == len(data) && err == nil {
		return n, nil
	}
	if n == 0 && (errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)) {
		return len(data), nil // Nothing went on the wire; safely drop progress.
	}
	// A partial JSON frame cannot be withdrawn. Never allow a later result
	// or notification to append to that frame, even if the SDK ignores the
	// cancelled notification's error.
	if err == nil {
		err = io.ErrShortWrite
	}
	w.poison = err
	return n, err
}
