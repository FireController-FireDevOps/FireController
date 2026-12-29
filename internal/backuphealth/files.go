package backuphealth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

var ErrInvalid = errors.New("backup health report is unavailable or invalid")

func safePath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\r\n")
}

func ValidateFiles(paths []string) error {
	if len(paths) > MaxFiles {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, path := range paths {
		if !safePath(path) || seen[path] {
			return ErrInvalid
		}
		seen[path] = true
	}
	return nil
}

func privateRegular(info os.FileInfo) bool {
	return info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

// readPrivate reads exactly one bounded private regular file, never a
// directory inventory.
func readPrivate(path string) ([]byte, error) {
	if !safePath(path) {
		return nil, ErrInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || !privateRegular(info) || info.Size() > MaxMirrorBytes {
		return nil, ErrInvalid
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrInvalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, ErrInvalid
	}
	body, err := io.ReadAll(io.LimitReader(file, MaxMirrorBytes+1))
	if err != nil || len(body) > MaxMirrorBytes {
		return nil, ErrInvalid
	}
	return body, nil
}

// ReadMirror reads exactly one bounded projection, never a directory inventory.
func ReadMirror(path string) (Mirror, error) {
	var result Mirror
	body, err := readPrivate(path)
	if err != nil || strictjson.Decode(body, &result) != nil || !result.Valid() {
		return Mirror{}, ErrInvalid
	}
	return result, nil
}

// DeployWait is the host runner's bounded, redacted custody wait record.
type DeployWait struct {
	Version     int    `json:"version"`
	InstanceID  string `json:"instance_id"`
	ObservedAt  string `json:"observed_at"`
	Lease       string `json:"lease"`
	WaitSeconds int64  `json:"wait_seconds"`
	PID         int    `json:"pid"`
	Unit        string `json:"unit"`
}

func ReadDeployWait(path string) (DeployWait, error) {
	var result DeployWait
	body, err := readPrivate(path)
	if err != nil || strictjson.Decode(body, &result) != nil {
		return DeployWait{}, ErrInvalid
	}
	return result, nil
}

// KeyCopy is the last result of the host job that keeps the backup key beside
// the offsite copies (tools/recovery/backup_key.py). FailingSince is empty
// while it works.
type KeyCopy struct {
	Version      int    `json:"version"`
	ObservedAt   string `json:"observed_at"`
	FailingSince string `json:"failing_since"`
	Problem      string `json:"problem"`
}

var keyCopyProblemPattern = regexp.MustCompile(`^[a-z0-9 ,_-]{0,100}$`)

func ReadKeyCopy(path string) (KeyCopy, error) {
	var result KeyCopy
	body, err := readPrivate(path)
	if err != nil || strictjson.Decode(body, &result) != nil || result.Version != 1 || !keyCopyProblemPattern.MatchString(result.Problem) {
		return KeyCopy{}, ErrInvalid
	}
	return result, nil
}

// WriteMirror atomically replaces only a private regular output in an existing
// private real directory. Symlinks and arbitrary existing output types refuse.
func WriteMirror(path string, value Mirror) error {
	return WriteMirrorContext(context.Background(), path, value)
}

// CheckMirrorOutput applies the writer's path checks without creating a file.
// A later write still checks the directory and any existing report again.
func CheckMirrorOutput(path string) error {
	_, err := mirrorOutput(path)
	return err
}

func mirrorOutput(path string) (os.FileInfo, error) {
	if !safePath(path) {
		return nil, ErrInvalid
	}
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, ErrInvalid
	}
	if !canPublishIn(dir) {
		return nil, ErrInvalid
	}
	return info, checkExistingMirror(path)
}

func checkExistingMirror(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return ErrInvalid
	}
	// ReadMirror checks the file type, permissions, size and contents.
	_, err := ReadMirror(path)
	return err
}

// WriteMirrorContext rechecks cancellation before publishing a staged report
// so a write stalled during preparation cannot replace a later result.
func WriteMirrorContext(ctx context.Context, path string, value Mirror) error {
	if !value.Valid() {
		return ErrInvalid
	}
	info, err := mirrorOutput(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	body, err := json.Marshal(value)
	if err != nil || len(body)+1 > MaxMirrorBytes {
		return ErrInvalid
	}
	file, err := os.CreateTemp(dir, ".backup-health-*")
	if err != nil {
		return ErrInvalid
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = file.Write(append(body, '\n')); err != nil {
		return ErrInvalid
	}
	if keepOwner(file, info) != nil {
		return ErrInvalid
	}
	if file.Sync() != nil || file.Close() != nil {
		return ErrInvalid
	}
	// Recheck before rename; rename never follows a replaced final symlink.
	if err := checkExistingMirror(path); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return backupphase.ContextStop(ctx).With(ErrInvalid)
	}
	if os.Rename(file.Name(), path) != nil {
		return ErrInvalid
	}
	parent, err := os.Open(dir)
	if err != nil {
		return ErrInvalid
	}
	defer parent.Close()
	// Windows does not support syncing a directory handle. The replacement's
	// file data was synced above; other platforms still require directory sync.
	if err := parent.Sync(); err != nil && runtime.GOOS != "windows" {
		return ErrInvalid
	}
	return nil
}

// RestoreProof is the host restore-proof unit's redacted result mirror.
type RestoreProof struct {
	Version           int    `json:"version"`
	InstanceID        string `json:"instance_id"`
	AttemptID         string `json:"attempt_id"`
	CustodyAcquiredAt string `json:"custody_acquired_at"`
	AttemptDeadlineAt string `json:"attempt_deadline_at"`
	ObservedAt        string `json:"observed_at"`
	State             string `json:"state"`
	CompletedAt       string `json:"completed_at,omitempty"`
	LastSuccessAt     string `json:"last_success_at,omitempty"`
	LastAttemptAt     string `json:"last_attempt_at"`
	Reason            string `json:"reason,omitempty"`
	BundleBytes       int64  `json:"bundle_bytes,omitempty"`
}

var invocationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (p RestoreProof) Valid() bool {
	observed, observedOK := timestamp(p.ObservedAt)
	custody, custodyOK := timestamp(p.CustodyAcquiredAt)
	deadline, deadlineOK := timestamp(p.AttemptDeadlineAt)
	if p.Version != 2 || !instancePattern.MatchString(p.InstanceID) || !invocationPattern.MatchString(p.AttemptID) ||
		!observedOK || !custodyOK || !deadlineOK || observed.Before(custody) || !deadline.After(custody) ||
		p.LastAttemptAt != p.CustodyAcquiredAt || p.BundleBytes < 0 || p.Reason != "" && !reasonPattern.MatchString(p.Reason) {
		return false
	}
	if p.LastSuccessAt != "" {
		success, valid := timestamp(p.LastSuccessAt)
		if !valid || success.After(observed) {
			return false
		}
	}
	switch p.State {
	case "running":
		return p.CompletedAt == ""
	case "failed":
		return p.CompletedAt == p.ObservedAt
	case "succeeded":
		return p.CompletedAt == p.ObservedAt && p.LastSuccessAt == p.CompletedAt
	}
	return false
}

// ReadRestoreProof reads one bounded private restore-proof mirror.
func ReadRestoreProof(path string) (RestoreProof, error) {
	var result RestoreProof
	body, err := readPrivate(path)
	if err != nil || strictjson.Decode(body, &result) != nil || !result.Valid() {
		return RestoreProof{}, ErrInvalid
	}
	return result, nil
}
