package cli

import (
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func jobProgressOption(operation, option string) bool {
	switch option {
	case "--key", "--expect-revision":
		return true
	case "--title", "--brief", "--brief-file", "--worker", "--status", "--progress", "--progress-file", "--next", "--next-file", "--evidence", "--add-blocker", "--clear-blocker", "--clear-reason", "--quiet-timeout-seconds", "--what-changed", "--what-changed-detail", "--change-size", "--expect-summary-revision", "--drop", "--drop-note", "--replaced-by",
		"--done-when", "--needs-check", "--check-off-reason", "--approved-work", "--asked-by", "--show-visitors", "--result", "--how-checked", "--check-matches", "--check-note":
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
		if raw, ok := values["--add-blocker"]; ok {
			var blocker jobblocker.Input
			if strictjson.Decode([]byte(raw), &blocker) != nil {
				return nil, false
			}
			call.patch.AddBlocker = &blocker
		}
		if id, ok := values["--clear-blocker"]; ok {
			call.patch.ClearBlocker = &jobblocker.Clear{ID: id, Reason: values["--clear-reason"]}
		} else if _, supplied := values["--clear-reason"]; supplied {
			return nil, false
		}
		if raw, ok := values["--quiet-timeout-seconds"]; ok {
			seconds, err := strconv.Atoi(raw)
			if err != nil {
				return nil, false
			}
			call.patch.QuietTimeoutSeconds = &seconds
		}
		for flag, dst := range map[string]**string{"--title": &call.patch.Title, "--brief": &call.patch.Brief, "--worker": &call.patch.WorkerID, "--status": &call.patch.Status} {
			if v, ok := values[flag]; ok {
				value := v
				*dst = &value
			}
		}
		title, titled := values["--what-changed"]
		body, detailed := values["--what-changed-detail"]
		size, sized := values["--change-size"]
		if detailed && !titled || titled && !detailed && !sized || sized && size == "" {
			return nil, false
		}
		summaryRevision, revisionSet := values["--expect-summary-revision"]
		if revisionSet && !titled && !sized {
			return nil, false
		}
		if titled || sized {
			call.patch.WhatChanged = &client.WhatChanged{Title: title, Body: body, Size: size}
			if revisionSet {
				v, err := strconv.ParseInt(summaryRevision, 10, 64)
				if err != nil || v < 0 || v == math.MaxInt64 {
					return nil, false
				}
				call.patch.WhatChanged.ExpectedRevision = &v
			}
		}
		if !parseJobFinish(values, &call.patch) {
			return nil, false
		}
		progress := &client.ProgressPatch{}
		for flag, dst := range map[string]**string{"--progress": &progress.Summary, "--next": &progress.Next} {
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
		if progress.Summary != nil || progress.Next != nil || progress.Evidence != nil {
			call.patch.Progress = progress
		}
		if client.ValidateJobPatch(call.patch) != nil {
			call.argumentDiagnostic = dropArgumentDiagnostic(call.patch.Dropped)
			return call, false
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
		data, ok = readChecklistFile(file)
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
func readChecklistFile(path string) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256<<10 {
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
	data, err := io.ReadAll(io.LimitReader(f, (256<<10)+1))
	return data, err == nil && len(data) <= 256<<10
}

// parseJobFinish reads what a job edit says about its end.
func parseJobFinish(values map[string]string, patch *client.UpdateJobRequest) bool {
	if v, ok := values["--done-when"]; ok {
		patch.DoneWhen = &v
	}
	if v, ok := values["--approved-work"]; ok {
		patch.ApprovedWork = &v
	}
	if v, ok := values["--asked-by"]; ok {
		patch.AskedBy = &v
	}
	flag := func(name string) (*bool, bool) {
		raw, ok := values[name]
		if !ok {
			return nil, true
		}
		value := raw == "true"
		return &value, value || raw == "false"
	}
	needs, valid := flag("--needs-check")
	if !valid {
		return false
	}
	patch.NeedsCheck = needs
	if patch.ShowVisitors, valid = flag("--show-visitors"); !valid {
		return false
	}
	if v, ok := values["--check-off-reason"]; ok {
		patch.CheckOffReason = &v
	}
	delivered, recorded := values["--result"]
	checked, described := values["--how-checked"]
	if described && !recorded {
		return false
	}
	if recorded {
		patch.Result = &client.JobResultInput{Delivered: delivered, HowChecked: checked}
	}
	reason, dropped := values["--drop"]
	dropNote, explained := values["--drop-note"]
	replacement, replaced := values["--replaced-by"]
	if (explained || replaced) && !dropped {
		return false
	}
	if dropped {
		patch.Dropped = &client.JobDropInput{Reason: reason, Note: dropNote, ReplacedBy: replacement}
	}
	matches, valid := flag("--check-matches")
	note, noted := values["--check-note"]
	if !valid || (matches != nil) != noted {
		return false
	}
	if matches != nil {
		patch.Check = &client.JobCheckInput{Matches: *matches, Note: note}
	}
	return true
}

// dropArgumentDiagnostic names what a drop is missing. It is nil when the
// mistake is somewhere else.
func dropArgumentDiagnostic(drop *client.JobDropInput) *diagnostic {
	if drop == nil {
		return nil
	}
	missing := ""
	switch {
	case drop.Reason == "other" && strings.TrimSpace(drop.Note) == "":
		missing = "Dropping a job with the reason other needs a note. Say why with --drop-note TEXT."
	case drop.Reason == "replaced" && drop.ReplacedBy == "":
		missing = "Dropping a job as replaced needs the job that takes over. Name it with --replaced-by JOB_ID."
	default:
		return nil
	}
	return &diagnostic{Code: "invalid_arguments", Message: missing, Action: "Nothing was sent. Add it and run the same command again."}
}
