//go:build linux

package mcpadapter

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Spawn a new process with a blocking pipe from the parent, not os.Pipe,
// whose Go-created file is already registered with the runtime poller.
func TestStdioProgressInheritedBlockingPipe(t *testing.T) {
	const child = "FC_TEST_INHERITED_PROGRESS_PIPE"
	if mode := os.Getenv(child); mode == "1" || mode == "blocked" {
		if err := os.Stdout.SetWriteDeadline(time.Time{}); !errors.Is(err, os.ErrNoDeadline) {
			t.Fatalf("inherited blocking stdout unexpectedly deadline-capable: %v", err)
		}
		writer, cleanup := newProgressStdioWriter(os.Stdout)
		if writer.progressWriter == nil {
			t.Fatal("inherited blocking pipe was not reopened")
		}
		if mode == "blocked" {
			pipe := writer.progressWriter.(*os.File)
			if err := pipe.SetWriteDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			// Pipe capacity depends on the host page size. Fill it under the
			// original deadline rather than assuming one write will block.
			chunk := make([]byte, 64<<10)
			for {
				n, err := pipe.Write(chunk)
				if errors.Is(err, os.ErrDeadlineExceeded) {
					break
				}
				if err != nil {
					t.Fatalf("fill inherited pipe: %v", err)
				}
				if n != len(chunk) {
					t.Fatalf("short inherited pipe write: %d of %d", n, len(chunk))
				}
			}
			if err := pipe.SetWriteDeadline(time.Time{}); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if n, err := writer.Write(progressFrame); err != nil || n != len(progressFrame) {
				t.Fatalf("blocked inherited progress %d %v", n, err)
			}
			if time.Since(started) > stdioProgressWriteBudget+2*time.Second {
				t.Fatal("inherited pipe deadline too slow")
			}
			cleanup()
			os.Exit(0)
		}
		if _, err := writer.Write(progressFrame); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(resultFrame); err != nil {
			t.Fatal(err)
		}
		cleanup()
		os.Exit(0)
	}
	for _, mode := range []string{"1", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			var fds [2]int
			if err := unix.Pipe2(fds[:], unix.O_CLOEXEC); err != nil {
				t.Fatal(err)
			}
			reader := os.NewFile(uintptr(fds[0]), "inherited-reader")
			writer := os.NewFile(uintptr(fds[1]), "inherited-writer")
			defer reader.Close()
			defer writer.Close()
			if flags, err := unix.FcntlInt(writer.Fd(), unix.F_GETFL, 0); err != nil || flags&unix.O_NONBLOCK != 0 {
				t.Fatalf("fixture is not blocking: %d %v", flags, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStdioProgressInheritedBlockingPipe$")
			cmd.Env = append(os.Environ(), child+"="+mode)
			cmd.Stdout = writer
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("inherited child failed: %v %s", err, stderr.String())
			}
			if flags, err := unix.FcntlInt(writer.Fd(), unix.F_GETFL, 0); err != nil || flags&unix.O_NONBLOCK != 0 {
				t.Fatalf("external parent's pipe flags changed: %d %v", flags, err)
			}
			_ = writer.Close()
			wire, err := io.ReadAll(reader)
			if mode == "blocked" {
				if err != nil || len(wire) == 0 || bytes.Contains(wire, progressFrame) {
					t.Fatalf("blocked inherited pipe leaked progress: %d bytes, %v", len(wire), err)
				}
				return
			}
			if err != nil || !bytes.Equal(wire, append(append([]byte{}, progressFrame...), resultFrame...)) {
				t.Fatalf("inherited pipe received %q, error %v", wire, err)
			}
		})
	}
}
