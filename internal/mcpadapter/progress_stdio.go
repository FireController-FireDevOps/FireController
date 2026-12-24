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

// Bound the entire encoded notification, including the caller's token and
// escaping. This is a memory bound, not an atomic stream-write guarantee.
const stdioProgressMaxFrameBytes = 4 << 10

type progressStdioWriter struct {
	writer         io.Writer
	progressWriter io.Writer
	tryProgress    func([]byte) (int, error)
	mu             sync.Mutex
	poison         error
	// An optional send may have started a frame. Own at most one bounded
	// suffix until the next required write, which already has ordinary
	// response blocking semantics.
	pendingProgress []byte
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
		if len(w.pendingProgress) != 0 {
			n, err := w.writer.Write(w.pendingProgress)
			if n != len(w.pendingProgress) || err != nil {
				if err == nil {
					err = io.ErrShortWrite
				}
				w.poison = err
				return 0, err // No bytes of the required frame were written.
			}
			w.pendingProgress = nil
		}
		return w.writer.Write(data)
	}
	if len(data) > stdioProgressMaxFrameBytes || len(w.pendingProgress) != 0 {
		return len(data), nil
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
	timedOut := errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
	if n == 0 && timedOut {
		return len(data), nil // Nothing went on the wire; safely drop progress.
	}
	if n > 0 && n < len(data) && (err == nil || timedOut) {
		// The prefix is irrevocable. Preserve the exact remaining bytes
		// before reporting acceptance, and finish them before any required
		// frame. Optional ticks never block trying to finish this suffix.
		w.pendingProgress = append([]byte(nil), data[n:]...)
		return len(data), nil
	}
	// An unknown or terminal write failure is still fail closed. Never
	// append a required frame to a corrupt or indeterminate prefix.
	if err == nil {
		err = io.ErrShortWrite
	}
	w.poison = err
	return n, err
}
