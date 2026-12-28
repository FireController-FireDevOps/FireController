package cli

import (
	"github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
	"strings"
)

type lifecycleInvocation struct {
	operation, key, project, worker string
	workStyle                       workstylemodel.SetRequest
}

func parseLifecycle(operation string, args []string) (*lifecycleInvocation, bool) {
	in := &lifecycleInvocation{operation: operation}
	allowed := map[string]bool{"--key": true, "--project": true}
	repeat := map[string]bool{}

	switch operation {
	case "projects work-style":
		allowed = map[string]bool{"--project": true, "--branch": true}
	case "projects work-style-set":
		allowed["--style"], allowed["--amount"], allowed["--branch"], allowed["--change"], allowed["--basis"], allowed["--worker"] = true, true, true, true, true, true
		repeat["--change"] = true
	default:
		return nil, false
	}
	values := map[string][]string{}
	var positional []string
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			positional = append(positional, args[i])
			continue
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		if !allowed[flag] || len(values[flag]) > 0 && !repeat[flag] {
			return nil, false
		}
		if !assigned {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "-") {
				return nil, false
			}
			value = args[i]
		}
		if value == "" {
			return nil, false
		}
		values[flag] = append(values[flag], value)
	}
	if len(positional) != 0 {
		return nil, false
	}
	first := func(flag string) string {
		if v := values[flag]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	in.key, in.project = first("--key"), first("--project")
	if allowed["--key"] && !validMutationKey(in.key) {
		return nil, false
	}
	if in.project != "" && !validResourceID(in.project) {
		return nil, false
	}
	switch operation {
	case "projects work-style":
		in.workStyle.Branch = first("--branch")
	case "projects work-style-set":
		in.worker = first("--worker")
		in.workStyle = workstylemodel.SetRequest{Style: first("--style"), Amount: first("--amount"), Branch: first("--branch"), Basis: first("--basis")}
		for _, change := range values["--change"] {
			setting, value, assigned := strings.Cut(change, "=")
			if _, again := in.workStyle.Changes[setting]; again || !assigned {
				return nil, false
			}
			if in.workStyle.Changes == nil {
				in.workStyle.Changes = map[string]string{}
			}
			in.workStyle.Changes[setting] = value
		}
		if !in.workStyle.Valid() || in.worker != "" && (in.project == "" || !validResourceID(in.worker)) {
			return nil, false
		}
	}
	return in, true
}
