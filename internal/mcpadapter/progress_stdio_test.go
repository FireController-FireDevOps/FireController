package mcpadapter

import (
	"bytes"
	"context"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"os"
	"testing"
	"time"
)

var progressFrame = []byte("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":\"w\",\"progress\":1}}\n")
var resultFrame = []byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"message\":\"notifications/progress\"}}\n")

type progressDeadlineTestWriter struct {
	bytes.Buffer
	deadline                           time.Time
	unavailable, partial, resetFailure bool
}

func (w *progressDeadlineTestWriter) SetWriteDeadline(d time.Time) error {
	if w.unavailable {
		return os.ErrNoDeadline
	}
	if d.IsZero() && w.resetFailure {
		return io.ErrClosedPipe
	}
	w.deadline = d
	return nil
}
func (w *progressDeadlineTestWriter) Write(data []byte) (int, error) {
	if !w.deadline.IsZero() {
		if w.partial {
			_, _ = w.Buffer.Write(data[:2])
			return 2, os.ErrDeadlineExceeded
		}
		return 0, os.ErrDeadlineExceeded
	}
	return w.Buffer.Write(data)
}

func TestStdioProgressDeadlineAndUnsupportedWriter(t *testing.T) {
	for _, underlying := range []io.Writer{&bytes.Buffer{}, &progressDeadlineTestWriter{unavailable: true}, &progressDeadlineTestWriter{}} {
		w := &progressStdioWriter{writer: underlying}
		if n, err := w.Write(progressFrame); n != len(progressFrame) || err != nil {
			t.Fatalf("drop %d %v", n, err)
		}
		if n, err := w.Write(resultFrame); n != len(resultFrame) || err != nil {
			t.Fatalf("result %d %v", n, err)
		}
		if got := underlying.(interface{ String() string }).String(); got != string(resultFrame) {
			t.Fatalf("late or unsupported progress: %q", got)
		}
	}
}
func TestStdioProgressResetFailurePoisons(t *testing.T) {
	for _, underlying := range []*progressDeadlineTestWriter{{resetFailure: true}} {
		w := &progressStdioWriter{writer: underlying}
		if _, err := w.Write(progressFrame); err == nil {
			t.Fatal("unsafe write succeeded")
		}
		before := underlying.String()
		if n, err := w.Write(resultFrame); n != 0 || err == nil {
			t.Fatal("poisoned frame was continued")
		}
		if underlying.String() != before {
			t.Fatal("poisoned writer touched wire")
		}
	}
}
func TestStdioProgressActualBlockedPipe(t *testing.T) {
	r, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer out.Close()
	if err = out.SetWriteDeadline(time.Time{}); errors.Is(err, os.ErrNoDeadline) {
		t.Skip("platform lacks pipe deadlines")
	} else if err != nil {
		t.Fatal(err)
	}
	// Fill the pipe until the writer times out; drain nothing until the
	// progress deadline has fired. No goroutine attempts late notification I/O.
	if err = out.SetWriteDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	// Pipe capacity depends on the host page size. Fill it under the
	// original deadline rather than assuming one write will block.
	chunk := make([]byte, 64<<10)
	for {
		n, err := out.Write(chunk)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			t.Fatalf("fill pipe: %v", err)
		}
		if n != len(chunk) {
			t.Fatalf("short pipe write: %d of %d", n, len(chunk))
		}
	}
	if err = out.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	w := &progressStdioWriter{writer: out}
	started := time.Now()
	if n, err := w.Write(progressFrame); n != len(progressFrame) || err != nil {
		t.Fatalf("blocked progress result %d %v", n, err)
	}
	if elapsed := time.Since(started); elapsed > stdioProgressWriteBudget+2*time.Second {
		t.Fatalf("progress blocked for %v", elapsed)
	}
	// A real result can still be emitted once the transport is writable.
	var received bytes.Buffer
	done := make(chan struct{})
	go func() { _, _ = io.Copy(&received, r); close(done) }()
	if _, err = w.Write(resultFrame); err != nil {
		t.Fatal(err)
	}
	out.Close()
	<-done
	if bytes.Contains(received.Bytes(), progressFrame) || !bytes.HasSuffix(received.Bytes(), resultFrame) {
		t.Fatal("late progress or missing result")
	}
}

// Exercise the pinned SDK transport's actual write semaphore. A notification
// behind a blocked ordinary response must unwind on cancellation even before
// it reaches our deadline-aware writer.
type gatedOrdinaryWriter struct {
	bytes.Buffer
	entered chan struct{}
	release chan struct{}
}

func (w *gatedOrdinaryWriter) Write(data []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.Buffer.Write(data)
}
func TestStdioProgressQueuedBehindOrdinaryWriteCancels(t *testing.T) {
	underlying := &gatedOrdinaryWriter{entered: make(chan struct{}), release: make(chan struct{})}
	reader, input := io.Pipe()
	defer input.Close()
	conn, err := (&mcp.IOTransport{Reader: reader, Writer: &progressStdioWriter{writer: underlying}}).Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	response, err := jsonrpc.DecodeMessage(resultFrame)
	if err != nil {
		t.Fatal(err)
	}
	progress, err := jsonrpc.DecodeMessage(progressFrame)
	if err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- conn.Write(t.Context(), response) }()
	defer func() { close(underlying.release); <-written }()
	select {
	case <-underlying.entered:
	case <-time.After(time.Second):
		t.Fatal("ordinary response did not reach wire")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queued := make(chan error, 1)
	go func() { queued <- conn.Write(ctx, progress) }()
	select {
	case <-queued:
		t.Fatal("queued progress escaped ordinary semaphore")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-queued:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued progress: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queued progress ignored cancellation")
	}
}

// A short optional write is not a discarded frame: only the bounded, owned
// suffix can precede the next ordinary response, with no optional I/O meanwhile.
func TestStdioProgressPartialRetainedUntilRequiredFrame(t *testing.T) {
	var underlying bytes.Buffer
	attempts := 0
	w := &progressStdioWriter{writer: &underlying, tryProgress: func(data []byte) (int, error) {
		attempts++
		return underlying.Write(data[:2])
	}}
	// bytes.Buffer.Write returns nil with the short count relative to original data.
	frame := append([]byte(nil), progressFrame...)
	if n, err := w.Write(frame); n != len(frame) || err != nil {
		t.Fatalf("partial progress %d %v", n, err)
	}
	copy(frame, bytes.Repeat([]byte{'x'}, len(frame)))
	if n, err := w.Write(progressFrame); n != len(progressFrame) || err != nil || attempts != 1 {
		t.Fatalf("second progress %d %v, attempts %d", n, err, attempts)
	}
	if underlying.Len() != 2 {
		t.Fatal("optional progress attempted additional I/O")
	}
	if n, err := w.Write(resultFrame); n != len(resultFrame) || err != nil {
		t.Fatalf("ordinary response %d %v", n, err)
	}
	if want := append(append([]byte(nil), progressFrame...), resultFrame...); !bytes.Equal(underlying.Bytes(), want) {
		t.Fatalf("wire %q, want %q", underlying.Bytes(), want)
	}
}

func TestStdioProgressPartialDeadlineRetainedUntilResult(t *testing.T) {
	underlying := &progressDeadlineTestWriter{partial: true}
	w := &progressStdioWriter{writer: underlying}
	if n, err := w.Write(progressFrame); n != len(progressFrame) || err != nil {
		t.Fatalf("partial deadline %d %v", n, err)
	}
	if n, err := w.Write(resultFrame); n != len(resultFrame) || err != nil {
		t.Fatalf("ordinary result %d %v", n, err)
	}
	want := append(append([]byte(nil), progressFrame...), resultFrame...)
	if !bytes.Equal(underlying.Bytes(), want) {
		t.Fatalf("wire %q, want %q", underlying.Bytes(), want)
	}
}

type failedProgressFlushWriter struct {
	bytes.Buffer
	calls int
}

func (w *failedProgressFlushWriter) Write(data []byte) (int, error) {
	w.calls++
	n, _ := w.Buffer.Write(data[:1])
	return n, io.ErrClosedPipe
}

func TestStdioProgressFailedSuffixFlushPoisonsBeforeResult(t *testing.T) {
	underlying := &failedProgressFlushWriter{}
	w := &progressStdioWriter{writer: underlying, tryProgress: func(data []byte) (int, error) {
		return underlying.Buffer.Write(data[:2])
	}}
	if _, err := w.Write(progressFrame); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write(resultFrame); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("failed flush %d %v", n, err)
	}
	wire := underlying.String()
	if n, err := w.Write(resultFrame); n != 0 || !errors.Is(err, io.ErrClosedPipe) || underlying.calls != 1 || underlying.String() != wire {
		t.Fatalf("corrupted wire continued %d %v", n, err)
	}
	if wire != string(progressFrame[:3]) {
		t.Fatalf("ordinary bytes appended to a broken suffix: %q", wire)
	}
}
