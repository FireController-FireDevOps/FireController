package cli

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

func jobProgressOption(operation, option string) bool {
	switch option {
	case "--key", "--expect-revision":
		return true
	case "--title", "--brief", "--brief-file", "--worker", "--status", "--progress", "--progress-file", "--next", "--next-file", "--blocker", "--evidence", "--add-blocker", "--clear-blocker", "--clear-reason", "--what-changed", "--what-changed-detail", "--expect-summary-revision":
		return operation == "update"
	case "--expect-checklist-revision", "--items", "--items-file":
		return operation == "checklist-set"
	default:
		return false
	}
}

func parseJobProgress(operation string, args []string) (*mutationInvocation, bool) {
	call := &mutationInvocation{operation: "jobs " + operation}
	values := make(map[string]string)
	var positions, evidence []string
	for i := 0; i < len(args); i++ {
		argument := args[i]
		if !strings.HasPrefix(argument, "-") {
			positions = append(positions, argument)
			continue
		}
		flag, value, assigned := strings.Cut(argument, "=")
		if !jobProgressOption(operation, flag) {
			return nil, false
		}
		if _, duplicate := values[flag]; duplicate && flag != "--evidence" {
			return nil, false
		}
		if !assigned {
			i++
			if i >= len(args) {
				return nil, false
			}
			value = args[i]
		}
		if !utf8.ValidString(value) {
			return nil, false
		}
		if flag == "--evidence" {
			evidence = append(evidence, value)
			if len(evidence) > 10 {
				return nil, false
			}
		}
		values[flag] = value
	}
	if len(positions) != 1 || !validResourceID(positions[0]) || !validMutationKey(values["--key"]) {
		return nil, false
	}
	revision, err := strconv.ParseInt(values["--expect-revision"], 10, 64)
	if err != nil || revision < 1 {
		return nil, false
	}
	call.id, call.key = positions[0], values["--key"]
	if operation == "update" {
		files := map[string]int{"--brief": 32 << 10, "--progress": 8 << 10, "--next": 8 << 10}
		if !prepareTextFiles(values, files) {
			return nil, false
		}
		call.patch = client.UpdateJobRequest{ExpectedRevision: revision}
		title, titleSet := values["--what-changed"]
		body, bodySet := values["--what-changed-detail"]
		summaryRevision, revisionSet := values["--expect-summary-revision"]
		if titleSet != bodySet || revisionSet && !titleSet {
			return nil, false
		}
		if titleSet {
			call.patch.WhatChanged = &client.WhatChanged{Title: &title, Body: &body}
			if revisionSet {
				v, err := strconv.ParseInt(summaryRevision, 10, 64)
				if err != nil || v < 0 || v == math.MaxInt64 {
					return nil, false
				}
				call.patch.WhatChanged.ExpectedRevision = &v
			}
		}
		if raw, ok := values["--add-blocker"]; ok {
			encoded, err := json.Marshal(map[string]any{"expected_revision": 1, "add_blocker": json.RawMessage(raw)})
			if err != nil {
				return nil, false
			}
			patch, err := client.DecodeJobPatch(encoded)
			if err != nil || patch.AddBlocker == nil {
				return nil, false
			}
			call.patch.AddBlocker = patch.AddBlocker
		}
		if id, ok := values["--clear-blocker"]; ok {
			call.patch.ClearBlocker = &jobblocker.Clear{ID: id, Reason: values["--clear-reason"]}
		} else if _, ok := values["--clear-reason"]; ok {
			return nil, false
		}
		for flag, dst := range map[string]**string{"--title": &call.patch.Title, "--brief": &call.patch.Brief, "--worker": &call.patch.WorkerID, "--status": &call.patch.Status} {
			if v, ok := values[flag]; ok {
				value := v
				*dst = &value
			}
		}
		progress := &client.ProgressPatch{}
		for flag, dst := range map[string]**string{"--progress": &progress.Summary, "--next": &progress.Next, "--blocker": &progress.Blocker} {
			if v, ok := values[flag]; ok {
				value := v
				*dst = &value
			}
		}
		if _, ok := values["--evidence"]; ok {
			if len(evidence) == 1 && evidence[0] == "" {
				evidence = []string{}
			} else {
				for _, ref := range evidence {
					if ref == "" {
						return nil, false
					}
				}
			}
			progress.Evidence = &evidence
		}
		if progress.Summary != nil || progress.Next != nil || progress.Blocker != nil || progress.Evidence != nil {
			call.patch.Progress = progress
		}
		if client.ValidateJobPatch(call.patch) != nil {
			return nil, false
		}
		if ok, failure := loadTextFiles(values, files); !ok {
			call.argumentDiagnostic = failure
			return call, false
		}
		for flag, dst := range map[string]**string{"--brief": &call.patch.Brief, "--progress": &progress.Summary, "--next": &progress.Next} {
			if _, fromFile := values[flag+"-file"]; fromFile {
				value := values[flag]
				*dst = &value
			}
		}
		return call, client.ValidateJobPatch(call.patch) == nil
	}
	checklistRevision, err := strconv.ParseInt(values["--expect-checklist-revision"], 10, 64)
	if err != nil || checklistRevision < 0 || checklistRevision == 1<<63-1 {
		return nil, false
	}
	items, literal := values["--items"]
	file, fromFile := values["--items-file"]
	if literal == fromFile {
		return nil, false
	}
	var data []byte
	if literal {
		data = []byte(items)
	} else {
		var ok bool
		data, ok = readRegularJobsFile(file, 256<<10)
		if !ok {
			return nil, false
		}
	}
	parsed, err := client.DecodeJobChecklistItems(data)
	if err != nil {
		return nil, false
	}
	call.checklist = client.ReplaceChecklistRequest{ExpectedJobRevision: revision, ExpectedRevision: checklistRevision, Items: parsed}
	return call, client.ValidateJobChecklistRequest(call.checklist) == nil
}

// Inspect before opening to avoid accidental FIFO/device waits. As with local
// profiles this does not claim protection against hostile filesystem races.
func readRegularJobsFile(path string, limit int64) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	return data, err == nil && int64(len(data)) <= limit
}
