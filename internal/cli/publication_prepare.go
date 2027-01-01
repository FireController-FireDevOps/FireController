package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/privateartifact"
)

type publicationPreparedReceipt struct {
	ExpectedRevision int64  `json:"expected_revision"`
	PreviewSHA256    string `json:"preview_sha256"`
	PreparedFile     string `json:"prepared_file"`
}

func publicationOutputFailure(code string) error {
	return &client.Error{Code: code, Message: "The prepared publication file could not be saved to the selected path.", Action: "Choose a new absolute output path in an existing directory. Publication was not changed; existing files are never replaced.", Status: 400}
}

func emitPreparedPublication(stdout, stderr io.Writer, value any) int {
	raw, err := json.Marshal(value)
	if err == nil {
		raw = append(raw, '\n')
		var n int
		n, err = stdout.Write(raw)
		if err == nil && n != len(raw) {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		return report(stderr, ExitConfig, "prepared_receipt_output_failed", "The prepared file was saved but its receipt could not be written.", "Keep the selected output file and run publication preview --file with it to recover its preview hash. Publication was not changed.")
	}
	return ExitSuccess
}

func preparePublicationOutput(in *publicationInvocation) error {
	if _, err := os.Lstat(in.output); !errors.Is(err, os.ErrNotExist) {
		return publicationOutputFailure("prepared_file_exists")
	}
	parentPath, _ := filepath.Split(in.output)
	parent, err := os.Stat(parentPath)
	if err != nil || !parent.IsDir() {
		return publicationOutputFailure("prepared_file_failed")
	}
	// Bound the complete model-facing receipt before credentials or requests.
	receipt := publicationPreparedReceipt{in.changes.ExpectedRevision, strings.Repeat("0", 64), in.output}
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw)+1 > 16<<10 {
		return publicationOutputFailure("prepared_receipt_too_large")
	}
	return nil
}

func executePublicationPreparation(ctx context.Context, c *client.Client, in *publicationInvocation) (publicationPreparedReceipt, error) {
	input, sha, err := c.PreparePublication(ctx, in.changes)
	if err != nil {
		return publicationPreparedReceipt{}, err
	}
	data, err := json.Marshal(input)
	if err != nil {
		return publicationPreparedReceipt{}, publicationOutputFailure("prepared_file_failed")
	}
	data = append(data, '\n')
	if err = savePreparedPublication(ctx, in.output, data); err != nil {
		return publicationPreparedReceipt{}, err
	}
	return publicationPreparedReceipt{input.ExpectedRevision, sha, in.output}, nil
}

// File modes are not Windows ACLs. On Windows the actual open handle must
// separately establish owner-only access on an ACL-enforcing volume.
func preparedPublicationPrivate(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

func preparedPublicationMatches(original, candidate os.FileInfo) bool {
	return preparedPublicationPrivate(candidate) && os.SameFile(original, candidate)
}

func preparedPublicationUncertain() error {
	return &client.Error{Code: "prepared_file_uncertain", Message: "A file was linked but the selected prepared artifact could not be confirmed.", Action: "Inspect the original output directory and use publication preview only on the intended file. Do not overwrite it. Publication was not changed."}
}

// Stage complete bytes privately and then link them atomically into the new
// path. The final path is never replaced, including if it becomes a symlink.
func savePreparedPublication(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dirPath, basename := filepath.Split(path)
	var f *os.File
	var dir *os.Root
	var stage string
	var err error
	if runtime.GOOS == "windows" {
		f, err = createPrivatePublicationFile(dirPath)
	} else {
		dir, err = os.OpenRoot(dirPath)
		if err == nil {
			defer dir.Close()
			stage = ".publication-prepare-" + rand.Text()
			f, err = dir.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		}
	}
	if err != nil {
		return publicationOutputFailure("prepared_file_failed")
	}
	defer func() {
		_ = f.Close()
		if dir != nil {
			_ = dir.Remove(stage)
		} else {
			_ = os.Remove(f.Name())
		}
	}()
	original, err := f.Stat()
	if err != nil || !preparedPublicationPrivate(original) || !privateartifact.CheckOpenedOwnerACL(f) {
		return publicationOutputFailure("prepared_file_failed")
	}
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return publicationOutputFailure("prepared_file_failed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if dir != nil {
		parent, statErr := dir.Stat(".")
		current, currentErr := os.Stat(dirPath)
		if statErr != nil || currentErr != nil || !os.SameFile(parent, current) {
			return publicationOutputFailure("prepared_file_failed")
		}
		staged, statErr := dir.Lstat(stage)
		if statErr != nil || !preparedPublicationMatches(original, staged) {
			return publicationOutputFailure("prepared_file_failed")
		}
		err = dir.Link(stage, basename)
	} else {
		// The Windows staging handle is opened without sharing; close it for
		// linking but retain the identity read from that exact private handle.
		if err := f.Close(); err != nil {
			return publicationOutputFailure("prepared_file_failed")
		}
		staged, statErr := os.Lstat(f.Name())
		if statErr != nil || !preparedPublicationMatches(original, staged) {
			return publicationOutputFailure("prepared_file_failed")
		}
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return publicationOutputFailure("prepared_file_exists")
		}
		return publicationOutputFailure("prepared_file_failed")
	}
	// A final file already exists on later durability failure. Preserve it so
	// the operator can inspect/re-preview it rather than silently rebuilding.
	if dir != nil {
		parent, syncErr := dir.Open(".")
		if syncErr == nil {
			syncErr = parent.Sync()
			_ = parent.Close()
		}
		if syncErr != nil {
			return &client.Error{Code: "prepared_file_uncertain", Message: "The prepared file exists but directory durability could not be confirmed.", Action: "Inspect the selected file and run publication preview with it; do not overwrite it. Publication was not changed."}
		}
		retained, retainedErr := dir.Lstat(basename)
		if retainedErr != nil || !preparedPublicationMatches(original, retained) {
			return preparedPublicationUncertain()
		}
	}
	selected, selectedErr := os.Lstat(path)
	if selectedErr != nil || !preparedPublicationMatches(original, selected) {
		return preparedPublicationUncertain()
	}
	if dir != nil && f.Close() != nil {
		return preparedPublicationUncertain()
	}
	return nil
}

func createPrivatePublicationFile(dir string) (*os.File, error) {
	return privateartifact.Create(dir, ".fc-publication-")
}
