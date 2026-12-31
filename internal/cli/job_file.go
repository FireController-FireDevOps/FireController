package cli

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func jobFileOption(operation, flag string) bool {
	switch operation {
	case "file-add":
		return slices.Contains([]string{"--file", "--caption", "--key"}, flag)
	case "file-remove":
		return flag == "--key"
	case "file-read":
		return flag == "--out"
	}
	return false
}

// jobFileValues splits a jobs file command into its IDs and options.
func jobFileValues(operation string, args []string, ids int) ([]string, map[string]string, bool) {
	values := map[string]string{}
	var positions []string
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			if !validResourceID(args[i]) {
				return nil, nil, false
			}
			positions = append(positions, args[i])
			continue
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		if _, repeated := values[flag]; repeated || !jobFileOption(operation, flag) {
			return nil, nil, false
		}
		if !assigned {
			i++
			if i >= len(args) {
				return nil, nil, false
			}
			value = args[i]
		}
		values[flag] = value
	}
	return positions, values, len(positions) == ids
}

func parseJobFile(operation string, args []string) (*mutationInvocation, bool) {
	call := &mutationInvocation{operation: "jobs " + operation}
	ids := 2
	if operation == "file-add" {
		ids = 1
	}
	positions, values, ok := jobFileValues(operation, args, ids)
	call.key = values["--key"]
	if !ok || !validMutationKey(call.key) {
		return nil, false
	}
	call.id = positions[0]
	if operation == "file-remove" {
		call.itemID = positions[1]
		return call, true
	}
	data, problem := readJobFile(values["--file"])
	if problem != "" {
		call.argumentDiagnostic = &diagnostic{Code: "invalid_arguments", Message: problem, Action: "Nothing was sent. Correct --file and run it again."}
		return call, false
	}
	call.file = client.AddJobFileRequest{Caption: values["--caption"], Data: base64.StdEncoding.EncodeToString(data)}
	return call, client.ValidateAddJobFile(call.file) == nil
}

func readJobFile(path string) ([]byte, string) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "The file in --file can't be read."
	}
	if info.Size() == 0 {
		return nil, "The file in --file is empty. Select a nonempty file."
	}
	if info.Size() > client.MaxJobFileBytes {
		return nil, "A job takes files of at most 1.5 MiB. Crop a larger picture or save it as JPEG."
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "The file in --file can't be read."
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, client.MaxJobFileBytes+1))
	if err != nil || len(data) == 0 || len(data) > client.MaxJobFileBytes {
		return nil, "The file in --file can't be read, or changed while it was read."
	}
	return data, ""
}

type jobFileRead struct{ job, file, out string }

func parseJobFileRead(args []string) (*jobFileRead, bool) {
	positions, values, ok := jobFileValues("file-read", args, 2)
	if !ok || values["--out"] == "" {
		return nil, false
	}
	return &jobFileRead{positions[0], positions[1], values["--out"]}, true
}

type savedJobFile struct {
	File    client.JobFile `json:"file"`
	SavedTo string         `json:"saved_to"`
}

// saveJobFile writes to a new file only, so it can't replace someone's work.
func saveJobFile(ctx context.Context, service *client.Client, read *jobFileRead) (savedJobFile, *diagnostic, error) {
	body, data, err := service.JobFile(ctx, read.job, read.file)
	if err != nil {
		return savedJobFile{}, nil, err
	}
	err = publishJobFile(read.out, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
	if errors.Is(err, errJobFileFolderMoved) {
		return savedJobFile{}, &diagnostic{Code: "output_failed", Message: "The folder in --out was moved or replaced while the file was being saved, so nothing was saved there.", Action: "Check the folder in --out and run it again."}, nil
	}
	if err != nil {
		return savedJobFile{}, &diagnostic{Code: "output_failed", Message: "The file in --out could not be written, or already exists.", Action: "Choose a new path in a folder you can write to."}, nil
	}
	return savedJobFile{body.File(), read.out}, nil, nil
}

var errJobFileFolderMoved = errors.New("job file folder moved")

// publishJobFile uses the same exclusive link as other CLI exports. A write
// or close failure never leaves partial data at the requested destination, and
// success means the new file is at path, even if its folder moved meanwhile.
func publishJobFile(path string, write func(*os.File) error) error {
	parent, name := filepath.Split(path)
	if parent == "" {
		parent = "."
	}
	dir, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	stage := ".fc-job-" + rand.Text()
	f, err := dir.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	original, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	owned := func(name string) bool {
		info, err := dir.Lstat(name)
		return err == nil && os.SameFile(original, info)
	}
	defer func() {
		if owned(stage) {
			_ = dir.Remove(stage)
		}
	}()
	err = write(f)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if !owned(stage) {
		return os.ErrInvalid
	}
	if err := dir.Link(stage, name); err != nil {
		return err
	}
	if saved, err := os.Lstat(path); err != nil || !os.SameFile(original, saved) {
		if owned(name) {
			_ = dir.Remove(name)
		}
		return errJobFileFolderMoved
	}
	return nil
}
