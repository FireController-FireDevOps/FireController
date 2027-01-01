package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const connectorProjectsTool = "connector_projects"

// Only the outer object changes. Nested schemas and all existing field contracts
// remain shared, read-only definitions; neither catalog can mutate the other.
func multiProjectDefinition(tool definition) definition {
	schema := maps.Clone(tool.schema)
	properties, _ := schema["properties"].(map[string]any)
	properties = maps.Clone(properties)
	if properties == nil {
		properties = make(map[string]any)
	}
	properties["project"] = map[string]any{
		"type": "string", "minLength": 1, "maxLength": 128,
		"description": "Required exact canonical project handle or project ID from connector_projects. No default. The selected project's bound worker acts on this call. Preserve this project, the exact arguments and key when recovering an uncertain write.",
	}
	required, _ := schema["required"].([]string)
	schema["required"] = append(append([]string(nil), required...), "project")
	schema["properties"] = properties
	tool.schema = schema
	return tool
}

// actingWorkerDefinition adds the acting-worker selector to a remote tool.
func actingWorkerDefinition(tool definition, required bool) definition {
	schema := maps.Clone(tool.schema)
	properties, _ := schema["properties"].(map[string]any)
	properties = maps.Clone(properties)
	if properties == nil {
		properties = make(map[string]any)
	}
	description := "The exact worker ID this chat acts as (see connector_projects). Optional for reads when there is exactly one bound worker in the selected project."
	if required {
		description = "The exact worker ID this chat acts as (see connector_projects). Required on every remote write, independent of any target worker."
		fields, _ := schema["required"].([]string)
		schema["required"] = append(append([]string(nil), fields...), "as_worker")
	}
	properties["as_worker"] = map[string]any{
		"type": "string", "minLength": 1, "maxLength": 128,
		"description": description,
	}
	schema["properties"] = properties
	tool.schema = schema
	return tool
}

const workerChoiceLimit = 20

// Only suggest IDs from a complete, short list. For a partial list the
// connector must be able to discover workers on later pages as well.
func workerChoice(binding core.ConnectorBinding) string {
	if binding.WorkersTruncated || len(binding.Workers) > workerChoiceLimit {
		return "Pass as_worker with the worker ID this chat acts as (see connector_projects). No request was sent."
	}
	return "Pass as_worker with one of these worker IDs: " + strings.Join(binding.Workers, ", ") + ". No request was sent."
}

// selectConnectorWorker fixes the acting worker of one call. A binding with
// several workers requires an explicit choice; nothing is defaulted.
func selectConnectorWorker(request *connectorRequest, worker string) (*connectorRequest, error) {
	workers := request.binding.Workers
	if len(workers) == 0 {
		workers = []string{request.binding.WorkerID}
	}
	if worker == "" {
		if len(workers) > 1 {
			return nil, diagnostic("invalid_arguments", "This connection may act as several workers in this project; say which one this chat is.", workerChoice(request.binding))
		}
		call := *request
		call.binding = call.binding.RequireSoleWorker()
		return &call, nil
	}
	if !slices.Contains(workers, worker) && !request.binding.AllowsUnlistedWorkerSelection() {
		return nil, diagnostic("invalid_arguments", "as_worker is not a worker this connection may act as in this project.", "Call connector_projects and use one of the listed worker IDs. No request was sent.")
	}
	call := *request
	call.binding.WorkerID = worker
	call.identity.WorkerID = worker
	return &call, nil
}

const connectorWorkerCursorMax = 4096

func connectorProjectsDefinition() definition {
	return definition{connectorProjectsTool, "List this connector credential's current projects and bounded worker IDs. Pass project_id and next_worker_cursor as worker_cursor for a project's next page. Remote writes require an exact as_worker; reads can omit it only for a project with exactly one eligible worker.", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project_id":    map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			"worker_cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": connectorWorkerCursorMax},
		},
		"additionalProperties": false,
	}}
}

func connectorProjectPageArguments(raw json.RawMessage) (project, cursor string, err error) {
	if len(raw) == 0 {
		return "", "", nil
	}
	var args struct {
		Project json.RawMessage `json:"project_id"`
		Cursor  json.RawMessage `json:"worker_cursor"`
	}
	if err := strictjson.Decode(raw, &args); err != nil {
		return "", "", invalidArguments()
	}
	if len(args.Project) == 0 && len(args.Cursor) == 0 {
		return "", "", nil
	}
	if json.Unmarshal(args.Project, &project) != nil || !client.ValidConnectorProjectID(project) ||
		json.Unmarshal(args.Cursor, &cursor) != nil || cursor == "" || len(cursor) > connectorWorkerCursorMax {
		return "", "", invalidArguments()
	}
	return project, cursor, nil
}

// Validate the original bytes before removing anything, including duplicates in
// nested documents. Retain all remaining bytes rather than re-encoding a map:
// existing parsers still enforce their own bounds, exact fields and null rules.
func selectedConnectorProjectArguments(raw json.RawMessage) (json.RawMessage, string, error) {
	return selectedConnectorArgument(raw, "project", true)
}

// selectedConnectorArgument removes one top-level string selector. An absent
// optional selector returns the bytes unchanged and an empty value.
func selectedConnectorArgument(raw json.RawMessage, field string, required bool) (json.RawMessage, string, error) {
	if len(raw) == 0 && !required {
		return raw, "", nil
	}
	if len(raw) > remoteBodyBytes || strictjson.Validate(raw) != nil {
		return nil, "", invalidArguments()
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, "", invalidArguments()
	}
	valid := validID
	if field == "project" {
		valid = client.ValidConnectorProjectID
	}
	var selected string
	var start, end int
	first, found := false, false
	for index := 0; decoder.More(); index++ {
		memberStart := int(decoder.InputOffset())
		key, _ := decoder.Token()
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, "", invalidArguments()
		}
		name, _ := key.(string)
		if strings.EqualFold(name, field) {
			if name != field || json.Unmarshal(value, &selected) != nil || !valid(selected) {
				return nil, "", invalidArguments()
			}
			start, end = memberStart, int(decoder.InputOffset())
			first, found = index == 0, true
		}
	}
	if !found {
		if required {
			return nil, "", invalidArguments()
		}
		return raw, "", nil
	}
	separator := -1
	if first {
		// A first member owns the following comma, other members own the
		// preceding comma. Whitespace outside that member stays untouched.
		for next := end; next < len(raw); next++ {
			if strings.ContainsRune(" \t\r\n", rune(raw[next])) {
				continue
			}
			if raw[next] == ',' {
				separator = next
			}
			break
		}
	} else {
		// More has positioned the decoder at the preceding comma.
		// Remove it separately so whitespace before the key survives.
		separator = start
		start++
		for start < end && strings.ContainsRune(" \t\r\n", rune(raw[start])) {
			start++
		}
	}
	cleaned := make(json.RawMessage, 0, len(raw)-(end-start))
	if separator >= 0 && !first {
		cleaned = append(cleaned, raw[:separator]...)
		cleaned = append(cleaned, raw[separator+1:start]...)
		cleaned = append(cleaned, raw[end:]...)
		return cleaned, selected, nil
	}
	cleaned = append(cleaned, raw[:start]...)
	if separator >= 0 {
		cleaned = append(cleaned, raw[end:separator]...)
		cleaned = append(cleaned, raw[separator+1:]...)
	} else {
		cleaned = append(cleaned, raw[end:]...)
	}
	return cleaned, selected, nil
}

// Project metadata lookups require the same current binding validation as tools.
type connectorProjectStore interface {
	ProjectHandle(context.Context, string) (string, error)
	CurrentConnectorAccess(context.Context, string) (core.ConnectorAccess, error)
	ReauthorizeConnector(context.Context, string, core.ConnectorBinding) error
}

func reauthorizeConnector(ctx context.Context, store connectorProjectStore, token string, binding core.ConnectorBinding) error {
	ctx, cancel := context.WithTimeout(ctx, remoteAuthBudget)
	defer cancel()
	return store.ReauthorizeConnector(ctx, token, binding)
}

func connectorProjectHandle(ctx context.Context, store connectorProjectStore, project string) (string, error) {
	handle, err := store.ProjectHandle(ctx, project)
	if err != nil {
		return "", connectorRecheckFailure(err, false)
	}
	if handle == "" {
		handle = project
	}
	return handle, nil
}

func selectConnectorProject(ctx context.Context, store connectorProjectStore, request *connectorRequest, project, worker string) (*connectorRequest, error) {
	if !request.access.MultiProject || project == "" {
		return nil, invalidArguments()
	}
	ctx, cancel := context.WithTimeout(ctx, remoteAuthBudget)
	defer cancel()
	var selected *core.ConnectorBinding
	// Opaque IDs need no metadata lookup and never use a global resolver.
	for _, binding := range request.access.Bindings {
		if project == binding.ProjectID {
			selected = &binding
			break
		}
	}
	if selected == nil {
		current, err := store.CurrentConnectorAccess(ctx, request.token)
		if err != nil {
			return nil, connectorRecheckFailure(err, false)
		}
		for _, binding := range request.access.Bindings {
			if !slices.ContainsFunc(current.Bindings, func(b core.ConnectorBinding) bool { return b.ProjectID == binding.ProjectID }) {
				continue
			}
			handle, err := connectorProjectHandle(ctx, store, binding.ProjectID)
			if err != nil {
				return nil, err
			}
			if project == handle {
				selected = &binding
				break
			}
		}
	}
	if selected == nil {
		return nil, diagnostic("invalid_arguments", "Select an active project from this connector's project catalog.", "Call connector_projects and use an exact project handle or project ID. No request was sent.")
	}
	// Preserve the initial permission pins, then reauthorize the exact
	// selected worker. A multi-worker binding has no implicit WorkerID.
	call := *request
	call.binding = *selected
	call.identity.ProjectID = selected.ProjectID
	call.identity.WorkerID = selected.WorkerID
	return selectCurrentConnectorWorker(ctx, store, &call, worker)
}

func selectCurrentConnectorWorker(ctx context.Context, store connectorProjectStore, request *connectorRequest, worker string) (*connectorRequest, error) {
	// An error that lists eligible workers is a roster read too.
	if n := len(request.binding.Workers); worker == "" && n > 1 && n <= workerChoiceLimit && !request.binding.WorkersTruncated {
		current, err := store.CurrentConnectorAccess(ctx, request.token)
		if err != nil {
			return nil, connectorRecheckFailure(err, false)
		}
		if !request.access.SameRoster(current) {
			return nil, connectorAccessChanged(false)
		}
	}
	call, err := selectConnectorWorker(request, worker)
	if err != nil {
		return nil, err
	}
	if err := reauthorizeConnector(ctx, store, call.token, call.binding); err != nil {
		if errors.Is(err, core.ErrConnectorWorkerSelectionRequired) {
			return nil, diagnostic("invalid_arguments", "This connection may act as several workers in this project; say which one this chat is.", "Pass as_worker with the worker ID this chat acts as (see connector_projects). No request was sent.")
		}
		return nil, connectorRecheckFailure(err, false)
	}
	return call, nil
}

type connectorProject struct {
	ProjectID        string   `json:"project_id"`
	ProjectHandle    string   `json:"project_handle"`
	WorkerID         string   `json:"worker_id,omitempty"`
	WorkerIDs        []string `json:"worker_ids"`
	HasMore          bool     `json:"has_more,omitempty"`
	NextWorkerCursor string   `json:"next_worker_cursor,omitempty"`
}

type connectorProjects struct {
	Projects []connectorProject `json:"projects"`
}

type connectorWildcardPageStore interface {
	ConnectorWildcardWorkers(context.Context, string, core.ConnectorBinding, string) (core.ConnectorWorkerPage, error)
}

func readConnectorWildcardPage(ctx context.Context, store connectorProjectStore, request *connectorRequest, binding core.ConnectorBinding, cursor string) (core.ConnectorWorkerPage, error) {
	pager, ok := store.(connectorWildcardPageStore)
	if !ok {
		return core.ConnectorWorkerPage{}, connectorAccessChanged(false)
	}
	page, err := pager.ConnectorWildcardWorkers(ctx, request.token, binding, cursor)
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "validation_failed" {
			return core.ConnectorWorkerPage{}, invalidArguments()
		}
		return core.ConnectorWorkerPage{}, connectorRecheckFailure(err, false)
	}
	return page, nil
}

func connectorProjectCatalogContinuation(ctx context.Context, store connectorProjectStore, request *connectorRequest, project, cursor string) (connectorProjects, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, binding := range request.access.Bindings {
		if binding.ProjectID != project {
			continue
		}
		page, err := readConnectorWildcardPage(ctx, store, request, binding, cursor)
		if err != nil {
			return connectorProjects{}, err
		}
		handle, err := connectorProjectHandle(ctx, store, project)
		if err != nil {
			return connectorProjects{}, err
		}
		// A full-roster prefix is not evidence about workers on this tail.
		// Re-read the actual page after handle resolution before releasing it.
		check, err := readConnectorWildcardPage(ctx, store, request, binding, cursor)
		if err != nil {
			return connectorProjects{}, err
		}
		if check.NextCursor != page.NextCursor || !slices.Equal(check.IDs, page.IDs) {
			return connectorProjects{}, connectorAccessChanged(false)
		}
		return connectorProjects{Projects: []connectorProject{{ProjectID: project, ProjectHandle: handle,
			WorkerIDs: page.IDs, HasMore: page.NextCursor != "", NextWorkerCursor: page.NextCursor}}}, nil
	}
	return connectorProjects{}, connectorAccessChanged(false)
}

func connectorProjectCatalog(ctx context.Context, store connectorProjectStore, request *connectorRequest) (connectorProjects, error) {
	if len(request.access.Bindings) == 0 {
		return connectorProjects{}, connectorAccessChanged(false)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	checkRoster := func() error {
		current, err := store.CurrentConnectorAccess(ctx, request.token)
		if err != nil {
			return connectorRecheckFailure(err, false)
		}
		if !request.access.SameRoster(current) {
			return connectorAccessChanged(false)
		}
		return nil
	}
	if err := checkRoster(); err != nil {
		return connectorProjects{}, err
	}
	value := connectorProjects{Projects: make([]connectorProject, 0, len(request.access.Bindings))}
	for _, binding := range request.access.Bindings {
		handle, err := connectorProjectHandle(ctx, store, binding.ProjectID)
		if err != nil {
			return connectorProjects{}, err
		}
		workers := binding.Workers
		if len(workers) == 0 {
			workers = []string{binding.WorkerID}
		}
		entry := connectorProject{ProjectID: binding.ProjectID, ProjectHandle: handle, WorkerID: binding.WorkerID, WorkerIDs: workers}
		if binding.WorkersTruncated {
			page, err := readConnectorWildcardPage(ctx, store, request, binding, "")
			if err != nil {
				return connectorProjects{}, err
			}
			if page.NextCursor == "" || !slices.Equal(page.IDs, workers) {
				return connectorProjects{}, connectorAccessChanged(false)
			}
			entry.HasMore = true
			entry.NextWorkerCursor = page.NextCursor
		}
		value.Projects = append(value.Projects, entry)
	}
	// Suppress the result if any current project, worker, or permission pin
	// changed while the canonical handles were being looked up.
	if err := checkRoster(); err != nil {
		return connectorProjects{}, err
	}
	return value, nil
}

// An uncertain write retains its project as well as its original key and body.
// Copy diagnostics so adding routing guidance cannot alter a shared error.
func connectorProjectReplayError(err error) error {
	const guidance = " Retain the original project selector; never recover this write in another project."
	var service *client.Error
	if errors.As(err, &service) && service.OutcomeUnknown {
		copy := *service
		copy.Action += guidance
		return &copy
	}
	var local *Diagnostic
	if errors.As(err, &local) && local.OutcomeUnknown {
		copy := *local
		copy.Action += guidance
		return &copy
	}
	return err
}
