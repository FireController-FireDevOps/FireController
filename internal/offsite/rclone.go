package offsite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

// A narrow transport makes failure/uncertain-result behavior independently
// testable. Production always uses the explicit rclone executable/configuration.
type transport interface {
	read(context.Context, string) ([]byte, error)
	put(context.Context, string, string) error
	get(context.Context, string, string, ...int64) error
	remove(context.Context, string) error
	// size reads the object's size; check compares it with a local file through
	// the provider's own checksum. Neither downloads the object.
	size(context.Context, string) (int64, error)
	check(context.Context, string, string) error
}

var notFound = errors.New("offsite object absent")

type rclone struct {
	c    Config
	work string
	// custody is the destination's locked lease file. Each rclone inherits it, so
	// the destination stays busy until rclone has exited even when a hard kill
	// takes this process first.
	custody *os.File
}
type boundedOutput struct {
	buffer   bytes.Buffer
	limit    int
	stop     context.CancelFunc
	exceeded bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		b.exceeded = true
		if b.stop != nil {
			b.stop()
		}
		return 0, io.ErrShortBuffer
	}
	return b.buffer.Write(p)
}

func newTransport(c Config, work string) (transport, error) {
	if _, err := privateRead(c.RcloneConfig, 1<<20); err != nil {
		return nil, err
	}
	s, err := os.Stat(c.RcloneBinary)
	if err != nil || !s.Mode().IsRegular() {
		return nil, failure("offsite_configuration_invalid")
	}
	return &rclone{c: c, work: work}, nil
}

// rcloneTransferMode selects rclone's own transfer cap for one command.
type rcloneTransferMode int

const (
	// rcloneReceiptStream is a receipt download: the local writer below owns
	// its exact byte bound, so rclone gets no cap of its own.
	rcloneReceiptStream rcloneTransferMode = iota
	rcloneOtherCommand
	rcloneDownload
	rcloneUpload
)

func (r *rclone) run(ctx context.Context, args ...string) ([]byte, error) {
	return r.runCommand(ctx, rcloneOtherCommand, args...)
}

func (r *rclone) command(ctx context.Context, mode rcloneTransferMode, args ...string) *exec.Cmd {
	base := []string{"--config", r.c.RcloneConfig, "--ask-password=false", "--retries", "1", "--low-level-retries", "2", "--contimeout", "10s", "--timeout", "30s", "--stats", "0", "--log-level", "ERROR"}
	switch mode {
	case rcloneOtherCommand, rcloneDownload:
		// rclone SizeSuffix reads a bare number as KiB; the cap is in bytes.
		base = append(base, "--max-transfer", strconv.FormatInt(r.c.MaxBundleBytes, 10)+"B", "--cutoff-mode", "HARD")
	case rcloneUpload:
		// CAUTIOUS checks the known source size against an exclusive
		// threshold, so one more byte lets an archive equal to the cap pass.
		base = append(base, "--max-transfer", strconv.FormatInt(r.c.MaxBundleBytes+1, 10)+"B", "--cutoff-mode", "CAUTIOUS")
	}
	cmd := exec.CommandContext(ctx, r.c.RcloneBinary, append(base, args...)...)
	cmd.Dir = r.work
	cmd.WaitDelay = 2 * time.Second
	processGroup(cmd)
	if r.custody != nil {
		inheritCustody(cmd, r.custody)
	}
	// Provider options, alternate remotes and interactive password commands are
	// not inherited from unrelated agent/session environment variables.
	for _, key := range []string{"PATH", "SystemRoot", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+r.work, "XDG_CACHE_HOME="+r.work, "TMPDIR="+r.work, "LANG=C.UTF-8", "NO_COLOR=1")
	cmd.Stderr = io.Discard
	return cmd
}

func (r *rclone) runCommand(ctx context.Context, mode rcloneTransferMode, args ...string) ([]byte, error) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.command(child, mode, args...)
	out := &boundedOutput{limit: 32 << 10, stop: cancel}
	cmd.Stdout = out
	err := runOffsiteChild(ctx, cmd)
	if out.exceeded {
		return nil, failure("offsite_output_limit")
	}
	if err != nil {
		var e *exec.ExitError
		if errors.As(err, &e) && (e.ExitCode() == 3 || e.ExitCode() == 4) {
			return nil, notFound
		}
		if transferStop(ctx, err) != backupphase.NoStop {
			return nil, err
		}
		// Only downloads read rclone's hard transfer-limit exit as a size
		// error; uploads keep their transport failure.
		if mode == rcloneDownload && errors.As(err, &e) && e.ExitCode() == 8 {
			return nil, failure("offsite_size_limit")
		}
		return nil, failure("offsite_transport_failed")
	}
	return out.buffer.Bytes(), nil
}
func (r *rclone) exactFileSize(ctx context.Context, name string) (int64, error) {
	// S3 can report an absent key as a virtual directory to --stat, and cat
	// can succeed with no files. A filtered parent listing distinguishes that
	// absence from a corrupt zero-byte receipt without listing archive bodies.
	i := strings.LastIndexByte(name, '/')
	if i < 0 {
		return 0, failure("offsite_configuration_invalid")
	}
	b, err := r.run(ctx, "lsjson", name[:i], "--files-only", "--max-depth", "1", "--include", name[i+1:])
	if err != nil {
		return 0, err
	}
	var matches []struct {
		Name  string
		Size  int64
		IsDir bool
	}
	if json.Unmarshal(b, &matches) != nil || matches == nil {
		return 0, failure("offsite_remote_conflict")
	}
	if len(matches) == 0 {
		return 0, notFound
	}
	if len(matches) != 1 || matches[0].Name != name[i+1:] || matches[0].IsDir || matches[0].Size < 0 {
		return 0, failure("offsite_remote_conflict")
	}
	return matches[0].Size, nil
}
func (r *rclone) read(ctx context.Context, name string) ([]byte, error) {
	size, err := r.exactFileSize(ctx, name)
	if err != nil {
		return nil, err
	}
	if size <= 0 || size > 4096 {
		return nil, failure("offsite_remote_conflict")
	}
	b, err := r.run(ctx, "cat", name)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != size {
		return nil, failure("offsite_remote_conflict")
	}
	return b, nil
}
func (r *rclone) put(ctx context.Context, source, name string) error {
	args := []string{"copyto", source, name, "--ignore-times"}
	if r.c.Verify == verifyChecksum {
		if info, err := os.Stat(source); err == nil && info.Size() <= maxChecksumBytes {
			// For a multipart upload rclone reports the checksum it sent along,
			// not one the provider computed from the bytes it received.
			args = append(args, "--s3-upload-cutoff", "5G")
		}
	}
	if r.c.MaxBundleBytes <= 0 || r.c.MaxBundleBytes > maxBundleBytes {
		return failure("offsite_configuration_invalid")
	}
	_, err := r.runCommand(ctx, rcloneUpload, args...)
	if errors.Is(err, notFound) {
		return failure("offsite_transport_failed")
	}
	return err
}
func (r *rclone) get(ctx context.Context, name, destination string, limits ...int64) error {
	if len(limits) > 1 {
		return failure("offsite_configuration_invalid")
	}
	if len(limits) == 1 {
		if limits[0] <= 0 || limits[0] > r.c.MaxBundleBytes {
			return failure("offsite_size_limit")
		}
	}
	if !filepath.IsAbs(destination) {
		return failure("offsite_configuration_invalid")
	}
	if len(limits) == 1 {
		return r.getReceiptBounded(ctx, name, destination, limits[0])
	}
	_, err := r.runCommand(ctx, rcloneDownload, "copyto", name, destination, "--ignore-times", "--local-no-preallocate")
	if err == nil {
		if chmodErr := os.Chmod(destination, 0600); chmodErr != nil {
			// S3 can resolve an absent key as a virtual directory: copyto
			// succeeds but creates no file. Probe that exact remote key before
			// blaming local storage; a present source still means local failure.
			if errors.Is(chmodErr, os.ErrNotExist) {
				if _, probeErr := r.exactFileSize(ctx, name); probeErr != nil {
					return probeErr
				}
			}
			return failure("offsite_storage_unavailable")
		}
	}
	return err
}

// getReceiptBounded owns the local file and enforces the receipt's exact
// size before each write, independently of rclone's transfer accounting: its
// HARD cutoff can refuse a valid stream of exactly the cap at a buffer edge.
func (r *rclone) getReceiptBounded(ctx context.Context, name, destination string, limit int64) error {
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	complete := false
	defer func() {
		_ = file.Close()
		if !complete {
			_ = os.Remove(destination)
		}
	}()
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.command(child, rcloneReceiptStream, "cat", name)
	out := &receiptDownloadWriter{file: file, remaining: limit, cancel: cancel}
	cmd.Stdout = out
	err = runOffsiteChild(ctx, cmd)
	if out.exceeded {
		return failure("offsite_size_limit")
	}
	if out.failed {
		return failure("offsite_storage_unavailable")
	}
	if transferStop(ctx, err) != backupphase.NoStop {
		return err
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 4) {
			return notFound
		}
		return failure("offsite_transport_failed")
	}
	if out.remaining == limit {
		// cat can succeed with no files for an absent S3 key.
		if _, err := r.exactFileSize(ctx, name); err != nil {
			return err
		}
	}
	if out.remaining != 0 {
		return failure("offsite_archive_invalid")
	}
	if err := file.Close(); err != nil {
		return failure("offsite_storage_unavailable")
	}
	complete = true
	return nil
}

type receiptDownloadWriter struct {
	file      io.Writer
	remaining int64
	cancel    context.CancelFunc
	exceeded  bool
	failed    bool
}

func (w *receiptDownloadWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		w.exceeded = true
		w.cancel()
		return 0, io.ErrShortBuffer
	}
	n, err := w.file.Write(p)
	w.remaining -= int64(n)
	if err != nil || n != len(p) {
		w.failed = true
		w.cancel()
		if err == nil {
			err = io.ErrShortWrite
		}
	}
	return n, err
}

func (r *rclone) size(ctx context.Context, name string) (int64, error) {
	return r.exactFileSize(ctx, name)
}

// check encrypts the local file again with the key material in the remote
// object's header and compares the result with the provider's checksum.
func (r *rclone) check(ctx context.Context, source, name string) error {
	i := strings.LastIndexByte(name, '/')
	if i < 0 {
		return failure("offsite_configuration_invalid")
	}
	dir, err := os.MkdirTemp(r.work, "check-")
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	defer os.RemoveAll(dir)
	local, log, file := filepath.Join(dir, "local"), filepath.Join(dir, "log"), name[i+1:]
	// rclone compares directories, so give the archive its remote name.
	if os.Mkdir(local, 0700) != nil || os.Link(source, filepath.Join(local, file)) != nil {
		return failure("offsite_storage_unavailable")
	}
	out, err := r.run(ctx, "cryptcheck", local, name[:i], "--one-way", "--combined", "-", "--log-level", "NOTICE", "--log-file", log)
	if errors.Is(err, notFound) {
		return failure("offsite_transport_failed")
	}
	if err != nil {
		return err
	}
	// Without a provider checksum rclone still reports a match and exits zero.
	// Only its log then says that nothing was compared.
	notes, err := os.ReadFile(log)
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	if string(out) != "= "+file+"\n" || !bytes.Contains(notes, []byte(": 1 matching files")) || bytes.Contains(notes, []byte("could not be checked")) {
		return failure("offsite_checksum_unavailable")
	}
	return nil
}
func (r *rclone) remove(ctx context.Context, name string) error {
	_, err := r.run(ctx, "deletefile", name)
	if errors.Is(err, notFound) {
		return nil
	}
	return err
}

// Linux delivers the parent-death signal when the starting thread exits.
func runOffsiteChild(ctx context.Context, cmd *exec.Cmd) error {
	// A provider can exit independently as cancellation races Wait. Attribute
	// only an actual cancellation (including before Start) or a killed child
	// for which our cancellation callback successfully requested termination.
	var killed atomic.Bool
	cancel := cmd.Cancel
	cmd.Cancel = func() error {
		err := cancel()
		if err == nil {
			killed.Store(true)
		}
		return err
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || killed.Load() && errors.As(err, &exit) && (exit.ExitCode() < 0 || runtime.GOOS == "windows")) {
		return stoppedTransfer(ctx)
	}
	return err
}
