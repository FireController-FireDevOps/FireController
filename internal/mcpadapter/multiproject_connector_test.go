package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func multiProjectUnitSession(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "catalog-unit-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		ss.Close()
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close(); ss.Close(); cancel() })
	return cs
}

func multiProjectUnitCatalog(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	tools := make(map[string]*mcp.Tool)
	cursor := ""
	for page := 0; page < 8; page++ {
		out, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range out.Tools {
			if tools[tool.Name] != nil {
				t.Fatal("duplicate catalog entry", tool.Name)
			}
			tools[tool.Name] = tool
		}
		if out.NextCursor == "" {
			return tools
		}
		if out.NextCursor == cursor || len(out.Tools) == 0 {
			t.Fatal("nonprogressing catalog")
		}
		cursor = out.NextCursor
	}
	t.Fatal("catalog exceeded bounded pages")
	return nil
}

func multiProjectUnitJSON(t *testing.T, value any) []byte {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func multiProjectUnitSchema(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()
	var schema map[string]any
	if err := json.Unmarshal(multiProjectUnitJSON(t, tool.InputSchema), &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestMultiProjectConnectorStaticCatalogPreservesExistingContracts(t *testing.T) {
	singleServer := connectorToolServer(profile.Binding{}, &remoteMCP{}, false, true)
	multiServer := connectorToolServer(profile.Binding{}, &remoteMCP{}, true, true)
	singleSession := multiProjectUnitSession(t, singleServer)
	single := multiProjectUnitCatalog(t, singleSession)
	if single[connectorProjectsTool] == nil {
		t.Fatal("single-project remote did not advertise project discovery")
	}
	beforeRemote := multiProjectUnitJSON(t, single)
	delete(single, connectorProjectsTool)
	multiSession := multiProjectUnitSession(t, multiServer)
	multi := multiProjectUnitCatalog(t, multiSession)
	stdio := multiProjectUnitCatalog(t, multiProjectUnitSession(t, boundServer(profile.Binding{})))
	if len(single) != len(stdio) {
		t.Fatal("single-project remote and stdio expose different tools")
	}
	for name, original := range single {
		native := stdio[name]
		if native == nil || !reflect.DeepEqual(original.Annotations, native.Annotations) || original.Description != native.Description {
			t.Fatalf("%s stdio description or annotations differ", name)
		}
		schema := multiProjectUnitSchema(t, original)
		nativeSchema := multiProjectUnitSchema(t, native)
		properties := schema["properties"].(map[string]any)
		if _, ok := properties["as_worker"]; !ok {
			t.Fatalf("%s remote schema lacks an acting-worker selector", name)
		}
		fields, _ := schema["required"].([]any)
		actorRequired := false
		ordinary := make([]any, 0, len(fields))
		for _, field := range fields {
			if field == "as_worker" {
				actorRequired = true
			} else {
				ordinary = append(ordinary, field)
			}
		}
		if actorRequired == original.Annotations.ReadOnlyHint {
			t.Fatalf("%s acting-worker requirement differs from its write classification", name)
		}
		delete(properties, "as_worker")
		if _, ok := nativeSchema["required"]; ok {
			schema["required"] = ordinary
		} else {
			delete(schema, "required")
		}
		if !reflect.DeepEqual(schema, nativeSchema) {
			t.Fatalf("%s schema differs from stdio beyond the acting-worker selector", name)
		}
	}
	if len(multi) != len(single)+1 || single[connectorProjectsTool] != nil {
		t.Fatal("multi-only discovery changed the original tool set")
	}
	for name, original := range single {
		t.Run(name, func(t *testing.T) {
			tool := multi[name]
			if tool == nil || !reflect.DeepEqual(original.Annotations, tool.Annotations) || original.Description != tool.Description {
				t.Fatal("existing description or annotations changed")
			}
			schema := multiProjectUnitSchema(t, tool)
			baseSchema := multiProjectUnitSchema(t, original)
			properties := schema["properties"].(map[string]any)
			project := properties["project"].(map[string]any)
			if project["type"] != "string" || project["minLength"] != float64(1) || project["maxLength"] != float64(128) {
				t.Fatal("project is not a required bounded string")
			}
			if _, exists := project["default"]; exists {
				t.Fatal("project has a default")
			}
			if _, exists := project["enum"]; exists {
				t.Fatal("catalog depends on mutable credential bindings")
			}
			required := schema["required"].([]any)
			if len(required) == 0 || required[len(required)-1] != "project" {
				t.Fatal("missing project requirement")
			}
			// Remove only the new selector and compare every original schema
			// member, including nested constraints and additionalProperties.
			delete(properties, "project")
			if oldRequired, exists := baseSchema["required"]; exists {
				if oldRequired == nil && len(required) != 1 || oldRequired != nil && !reflect.DeepEqual(required[:len(required)-1], oldRequired) {
					t.Fatal("existing required properties changed")
				}
				schema["required"] = oldRequired
			} else {
				if len(required) != 1 {
					t.Fatalf("formerly optional fields became required: %v", required)
				}
				delete(schema, "required")
			}
			if !reflect.DeepEqual(schema, baseSchema) || schema["additionalProperties"] != false {
				t.Fatal("existing schema contract changed")
			}
		})
	}
	projects := multi[connectorProjectsTool]
	if projects == nil || projects.Annotations == nil || !projects.Annotations.ReadOnlyHint || !projects.Annotations.IdempotentHint || projects.Annotations.DestructiveHint == nil || *projects.Annotations.DestructiveHint || projects.Annotations.OpenWorldHint == nil || *projects.Annotations.OpenWorldHint {
		t.Fatal("project catalog annotations are not read-only and closed-world")
	}
	projectSchema := multiProjectUnitSchema(t, projects)
	projectProperties := projectSchema["properties"].(map[string]any)
	if len(projectProperties) != 2 || projectSchema["additionalProperties"] != false {
		t.Fatal("project catalog should expose only optional continuation arguments")
	}
	for _, key := range []string{"project_id", "worker_cursor"} {
		field, ok := projectProperties[key].(map[string]any)
		if !ok || field["type"] != "string" {
			t.Fatalf("project catalog continuation parameter %s must be a string", key)
		}
	}
	if required, ok := projectSchema["required"].([]any); ok && len(required) != 0 {
		t.Fatal("first catalog page must remain actor-free and argument-free")
	}
	// Stable SDK cursors must remain usable across stateless connections to the
	// same prebuilt catalog, without adding/removing tools per credential call.
	page, err := multiSession.ListTools(t.Context(), nil)
	if err != nil || page.NextCursor == "" {
		t.Fatal("expected a paginated multi-project catalog", err)
	}
	other := multiProjectUnitSession(t, multiServer)
	a, err := multiSession.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: page.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	b, err := other.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: page.NextCursor})
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatal("prebuilt catalog pagination changed between connections", err)
	}
	if !bytes.Equal(beforeRemote, multiProjectUnitJSON(t, multiProjectUnitCatalog(t, singleSession))) {
		t.Fatal("building or reading the multi catalog mutated the single catalog")
	}
}

func TestMultiProjectConnectorSchemaCopiesOuterState(t *testing.T) {
	required := make([]string, 1, 8)
	required[0] = "document"
	original := definition{"example", "description", map[string]any{
		"type": "object", "$id": "retained-schema-id", "additionalProperties": false,
		"required": required, "properties": map[string]any{"document": map[string]any{"type": "object"}},
	}}
	before := multiProjectUnitJSON(t, original.schema)
	converted := multiProjectDefinition(original)
	if !bytes.Equal(before, multiProjectUnitJSON(t, original.schema)) {
		t.Fatal("conversion mutated original schema")
	}
	converted.schema["$id"] = "different"
	converted.schema["required"].([]string)[0] = "different"
	converted.schema["properties"].(map[string]any)["another"] = true
	if !bytes.Equal(before, multiProjectUnitJSON(t, original.schema)) {
		t.Fatal("converted outer schema, required list or properties alias the original")
	}
}

func TestMultiProjectConnectorArgumentsRemoveOnlySelector(t *testing.T) {
	cases := []struct{ raw, cleaned string }{
		{`{"project":"alpha"}`, `{}`},
		{`{"project":"alpha","limit":2}`, `{"limit":2}`},
		{`{"limit":2,"project":"alpha"}`, `{"limit":2}`},
		{`{"limit":2,"project":"alpha","status":"open"}`, `{"limit":2,"status":"open"}`},
		{" \n{ \t\"project\" : \"alpha\" \n, \"limit\":2 } \t", " \n{ \t \n \"limit\":2 } \t"},
		// The space before the comma, the space after it, and the space
		// after the selector value are distinct surviving bytes.
		{"{\"limit\":2 , \"project\" : \"alpha\" \n }", "{\"limit\":2   \n }"},
		{`{"pro\u006aect":"alpha","document": { "project":"nested", "n": 1e2, "text":"\u0061" }}`, `{"document": { "project":"nested", "n": 1e2, "text":"\u0061" }}`},
	}
	for _, tt := range cases {
		t.Run(tt.raw, func(t *testing.T) {
			raw := []byte(tt.raw)
			before := slices.Clone(raw)
			cleaned, project, err := selectedConnectorProjectArguments(raw)
			if err != nil || project != "alpha" || strictjson.Validate(cleaned) != nil || string(cleaned) != tt.cleaned {
				t.Fatalf("selected=%q cleaned=%q err=%v, want %q", project, cleaned, err, tt.cleaned)
			}
			if !bytes.Equal(raw, before) {
				t.Fatal("selector removal changed the original arguments")
			}
		})
	}
}

func TestMultiProjectConnectorArgumentsPreserveOriginalParserContracts(t *testing.T) {
	// Keep the original parser's encoded-byte limit, even for whitespace.
	raw := `{"project":"alpha",` + strings.Repeat(" ", 16<<10) + `"limit":2}`
	cleaned, _, err := selectedConnectorProjectArguments([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseArguments("jobs_list", cleaned); err == nil {
		t.Fatal("selector removal weakened the original argument byte budget")
	}
	for _, raw := range []string{
		`{"project":"alpha","limit":null}`, `{"project":"alpha","Limit":2}`,
		`{"project":"alpha","profile":"another"}`, `{"project":"alpha","worker_id":null}`,
	} {
		cleaned, _, err := selectedConnectorProjectArguments([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseArguments("jobs_list", cleaned); err == nil {
			t.Fatalf("existing parser accepted invalid remaining fields: %s", raw)
		}
	}
}

func TestMultiProjectConnectorArgumentsRejectBeforeDispatch(t *testing.T) {
	cases := []string{
		"", `{}`, `null`, `[]`, `"alpha"`, `{"limit":2}`, `{"project":null}`,
		`{"project":3}`, `{"project":true}`, `{"project":[]}`, `{"project":{}}`,
		`{"project":""}`, `{"project":" alpha"}`, `{"project":"alpha "}`, `{"project":"alpha\n"}`,
		`{"Project":"alpha"}`, `{"PROJECT":"alpha"}`, `{"project":"alpha","Project":"alpha"}`,
		`{"project":"alpha","project":"beta"}`, `{"project":"alpha","pro\u006aect":"beta"}`,
		`{"project":"alpha","limit":1,"limit":2}`,
		`{"project":"alpha","document":{"value":1,"value":2}}`,
		`{"project":"alpha","document":{"value":"\ud800"}}`,
		`{"project":"alpha"} {}`, `{"project":"alpha",}`, `{"project":"` + strings.Repeat("x", 129) + `"}`,
		`{"project":"alpha","body":"` + strings.Repeat("x", remoteBodyBytes) + `"}`,
		"{\"project\":\"alpha\",\"body\":\"\xff\"}",
	}
	for index, raw := range cases {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			cleaned, project, err := selectedConnectorProjectArguments([]byte(raw))
			var diagnostic *Diagnostic
			if !errors.As(err, &diagnostic) || diagnostic.Code != "invalid_arguments" || cleaned != nil || project != "" {
				t.Fatal("invalid selector or non-strict JSON survived selection")
			}
		})
	}
}

type multiProjectUnitStore struct {
	mu           sync.Mutex
	handles      map[string]string
	active       map[string]string // Exact project-to-worker binding, not a project allowlist.
	extra        map[string][]string
	single       bool
	rosterChecks int
	lookups      []string
	checks       []core.ConnectorBinding
	onLookup     func(string)
	handleFail   bool
}

func (s *multiProjectUnitStore) ProjectHandle(ctx context.Context, project string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lookups = append(s.lookups, project)
	if s.onLookup != nil {
		s.onLookup(project)
	}
	if s.handleFail {
		return "", errors.New("metadata unavailable")
	}
	return s.handles[project], ctx.Err()
}

func (s *multiProjectUnitStore) CurrentConnectorAccess(ctx context.Context, _ string) (core.ConnectorAccess, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rosterChecks++
	if err := ctx.Err(); err != nil {
		return core.ConnectorAccess{}, err
	}
	access := core.ConnectorAccess{MultiProject: !s.single}
	for _, project := range []string{"project-one", "project-two"} {
		if worker := s.active[project]; worker != "" {
			binding := core.ConnectorBinding{ProjectID: project, WorkerID: worker, Workers: []string{worker}}
			binding.Workers = append(binding.Workers, s.extra[project]...)
			if len(binding.Workers) > 1 {
				binding.WorkerID = ""
				access.MultiWorker = true
			}
			access.Bindings = append(access.Bindings, binding)
		}
	}
	return access, nil
}

func (s *multiProjectUnitStore) ReauthorizeConnector(ctx context.Context, token string, binding core.ConnectorBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks = append(s.checks, binding)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if token != "unit-credential" || (s.active[binding.ProjectID] != binding.WorkerID && !slices.Contains(s.extra[binding.ProjectID], binding.WorkerID)) || binding.WorkerID == "" {
		return errors.New("inactive binding")
	}
	return nil
}

func multiProjectUnitAccess() (*connectorRequest, *multiProjectUnitStore) {
	return &connectorRequest{
		identity: profile.Context{Profile: "connector", ServerURL: "https://unit.example.test", InstanceID: "unit-instance"},
		access: core.ConnectorAccess{MultiProject: true, Bindings: []core.ConnectorBinding{
			{ProjectID: "project-one", WorkerID: "worker-one", Workers: []string{"worker-one"}},
			{ProjectID: "project-two", WorkerID: "worker-two", Workers: []string{"worker-two"}},
		}}, token: "unit-credential", lifetime: context.Background(),
	}, &multiProjectUnitStore{
		handles: map[string]string{"project-one": "alpha", "project-two": "beta", "foreign-project": "foreign"},
		active:  map[string]string{"project-one": "worker-one", "project-two": "worker-two"},
	}
}

func TestMultiProjectConnectorSelectsExactActiveBindingWithoutSharedState(t *testing.T) {
	request, store := multiProjectUnitAccess()
	before := *request
	before.access.Bindings = slices.Clone(request.access.Bindings)
	for i := range before.access.Bindings {
		before.access.Bindings[i].Workers = slices.Clone(request.access.Bindings[i].Workers)
	}
	for _, tt := range []struct{ selector, project, worker string }{
		{"alpha", "project-one", "worker-one"}, {"beta", "project-two", "worker-two"},
		{"project-one", "project-one", "worker-one"}, {"project-two", "project-two", "worker-two"},
	} {
		t.Run(tt.selector, func(t *testing.T) {
			selected, err := selectConnectorProject(t.Context(), store, request, tt.selector, "")
			if err != nil || selected == request || selected.identity.ProjectID != tt.project || selected.identity.WorkerID != tt.worker {
				t.Fatalf("incorrect explicit binding: %+v, %v", selected, err)
			}
			if selected.binding.ProjectID != tt.project || selected.binding.WorkerID != tt.worker || selected.token != request.token || selected.lifetime != request.lifetime {
				t.Fatal("dispatch lost its selected reauthorization/replay binding")
			}
			if selected.identity.ServerURL != request.identity.ServerURL || selected.identity.InstanceID != request.identity.InstanceID {
				t.Fatal("project selector changed repository connection identity")
			}
		})
	}
	for _, selector := range []string{"", "Alpha", "BETA", " alpha", "alpha ", "foreign", "foreign-project", "public-slug", "worker-one"} {
		if _, err := selectConnectorProject(t.Context(), store, request, selector, ""); err == nil {
			t.Fatalf("noncanonical or unauthorized selector accepted: %q", selector)
		}
	}
	for _, project := range store.lookups {
		if project != "project-one" && project != "project-two" {
			t.Fatal("looked up metadata outside current credential bindings")
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			project, worker := "project-one", "worker-one"
			if i%2 != 0 {
				project, worker = "project-two", "worker-two"
			}
			selected, err := selectConnectorProject(t.Context(), store, request, project, "")
			if err != nil || selected.identity.ProjectID != project || selected.identity.WorkerID != worker {
				t.Error("parallel call switched project or worker", err)
			}
		}(i)
	}
	wg.Wait()
	if !reflect.DeepEqual(*request, before) {
		t.Fatal("selection mutated shared request identity or access")
	}
	// Even with several authorized projects there is never an implicit default;
	// the immutable credential mode, not active-binding count, selects the shape.
	request.access.Bindings = request.access.Bindings[:1]
	if _, err := selectConnectorProject(t.Context(), store, request, "", ""); err == nil {
		t.Fatal("one remaining active binding acquired a default")
	}
	request.access.MultiProject = false
	if _, err := selectConnectorProject(t.Context(), store, request, "alpha", ""); err == nil {
		t.Fatal("single-project connector accepted a selector")
	}
}

func TestMultiProjectConnectorProjectCatalogIsMinimalAndRevalidated(t *testing.T) {
	request, store := multiProjectUnitAccess()
	out, err := connectorProjectCatalog(t.Context(), store, request)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"projects":[{"project_id":"project-one","project_handle":"alpha","worker_id":"worker-one","worker_ids":["worker-one"]},{"project_id":"project-two","project_handle":"beta","worker_id":"worker-two","worker_ids":["worker-two"]}]}`
	if string(multiProjectUnitJSON(t, out)) != want {
		t.Fatalf("catalog exposed fields beyond active identities or mismatched workers: %+v", out)
	}
	if store.rosterChecks != 2 {
		t.Fatal("catalog did not validate before lookup and recheck before delivery")
	}
	delete(store.active, "project-two")
	store.lookups = nil
	out, err = connectorProjectCatalog(t.Context(), store, request)
	if err == nil || len(out.Projects) != 0 || slices.Contains(store.lookups, "project-two") {
		t.Fatal("inactive binding reached a metadata lookup or partial catalog result")
	}
	if _, err := selectConnectorProject(t.Context(), store, request, "project-two", ""); err == nil {
		t.Fatal("ID selection bypassed active credential validation")
	}
	store.active["project-two"] = "other-worker"
	if _, err := selectConnectorProject(t.Context(), store, request, "project-two", ""); err == nil {
		t.Fatal("project-only authorization accepted the wrong acting worker")
	}
	store.active["project-two"] = "worker-two"
	store.onLookup = func(project string) { delete(store.active, "project-one") }
	out, err = connectorProjectCatalog(t.Context(), store, request)
	if err == nil || len(out.Projects) != 0 {
		t.Fatal("revocation during lookup leaked the catalog")
	}
}

func TestMultiProjectConnectorProjectHandleFallbackAndCancellation(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			request, store := multiProjectUnitAccess()
			store.handles = nil
			store.handleFail = failed
			out, err := connectorProjectCatalog(t.Context(), store, request)
			if failed {
				if err == nil || len(out.Projects) != 0 {
					t.Fatal("catalog suppressed a metadata storage error")
				}
				if _, err := selectConnectorProject(t.Context(), store, request, "project-one", ""); err != nil {
					t.Fatal("opaque ID selection unnecessarily depends on handle lookup", err)
				}
				return
			}
			if err != nil || len(out.Projects) != 2 {
				t.Fatal("authorized opaque IDs require friendly metadata", err)
			}
			for _, project := range out.Projects {
				if project.ProjectHandle != project.ProjectID {
					t.Fatal("missing canonical handle did not fall back to ID")
				}
				if _, err := selectConnectorProject(t.Context(), store, request, project.ProjectID, ""); err != nil {
					t.Fatal("fallback project ID cannot be selected", err)
				}
			}
		})
	}
	request, store := multiProjectUnitAccess()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := connectorProjectCatalog(ctx, store, request); err == nil || len(store.lookups) != 0 {
		t.Fatal("canceled credential validation reached catalog metadata")
	}
	if _, err := selectConnectorProject(ctx, store, request, "project-one", ""); err == nil {
		t.Fatal("canceled credential validation selected a binding")
	}
}

func TestMultiProjectConnectorUncertainReplayRetainsProject(t *testing.T) {
	service := &client.Error{Code: "outcome_unknown", Message: "unchanged", Action: "Recover with original key.", OutcomeUnknown: true}
	local := connectorAccessChanged(true)
	for _, original := range []error{service, local} {
		before := multiProjectUnitJSON(t, original)
		updated := connectorProjectReplayError(original)
		if updated == original || !bytes.Equal(before, multiProjectUnitJSON(t, original)) {
			t.Fatal("project replay guidance mutated the original diagnostic")
		}
		out := resultFailure(updated)
		var value struct {
			Error Diagnostic `json:"error"`
		}
		if json.Unmarshal(multiProjectUnitJSON(t, out.StructuredContent), &value) != nil || !value.Error.OutcomeUnknown || !strings.Contains(value.Error.Action, "original project selector") {
			t.Fatal("uncertain write lost project-specific recovery guidance")
		}
	}
	read := connectorAccessChanged(false)
	if connectorProjectReplayError(read) != read || connectorProjectReplayError(nil) != nil {
		t.Fatal("project recovery changed a known read failure")
	}
}

func TestConnectorDiscoveryAndExplicitMultiWorkerPositive(t *testing.T) {
	request, store := multiProjectUnitAccess()
	single := *request
	single.access = core.ConnectorAccess{Bindings: request.access.Bindings[:1]}
	delete(store.active, "project-two")
	store.single = true
	catalog, err := connectorProjectCatalog(t.Context(), store, &single)
	if err != nil || len(catalog.Projects) != 1 || catalog.Projects[0].WorkerID != "worker-one" {
		t.Fatalf("single connector discovery: %+v, %v", catalog, err)
	}

	store.single = false
	store.active["project-two"] = "worker-two"
	store.extra = map[string][]string{"project-one": {"worker-peer"}}
	request.access, err = store.CurrentConnectorAccess(t.Context(), request.token)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err = connectorProjectCatalog(t.Context(), store, request)
	if err != nil || len(catalog.Projects) != 2 || catalog.Projects[0].WorkerID != "" ||
		!slices.Equal(catalog.Projects[0].WorkerIDs, []string{"worker-one", "worker-peer"}) {
		t.Fatalf("multiworker discovery: %+v, %v", catalog, err)
	}
	for _, worker := range catalog.Projects[0].WorkerIDs {
		for _, selector := range []string{"alpha", "project-one"} {
			call, err := selectConnectorProject(t.Context(), store, request, selector, worker)
			if err != nil || call.identity.ProjectID != "project-one" || call.identity.WorkerID != worker {
				t.Fatalf("explicit admitted worker: %+v, %v", call, err)
			}
		}
	}
}

func TestConnectorProjectWorkerPageArgumentsAcceptOrdinaryContinuation(t *testing.T) {
	project, cursor, err := connectorProjectPageArguments([]byte(`{"project_id":"project-one","worker_cursor":"ordinary-continuation"}`))
	if err != nil || project != "project-one" || cursor != "ordinary-continuation" {
		t.Fatal("the read-only discovery continuation did not preserve selectors", err)
	}
	project, cursor, err = connectorProjectPageArguments([]byte(`{}`))
	if err != nil || project != "" || cursor != "" {
		t.Fatal("the original no-argument discovery changed", err)
	}
}

func TestConnectorSelectorKeepsWhitespaceBeforeMiddleAndLastKey(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"{\"limit\":2, \n\t\"project\":\"project_demo\", \"offset\":1}", "{\"limit\":2 \n\t, \"offset\":1}"},
		{"{\"limit\":2, \n\t\"project\":\"project_demo\"}", "{\"limit\":2 \n\t}"},
	} {
		got, project, err := selectedConnectorProjectArguments(json.RawMessage(tc.raw))
		if err != nil || project != "project_demo" || string(got) != tc.want {
			t.Fatalf("ordinary selector removal: got %q, project=%q, err=%v", got, project, err)
		}
	}
}

func TestModernUnsupportedNamedMethodsUseHeaderValidationFirst(t *testing.T) {
	for _, tc := range []struct{ method, field, selector string }{
		{"resources/read", "uri", "file:///example/readme"},
		{"prompts/get", "name", "summarize"},
	} {
		for _, withName := range []bool{true, false} {
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":%q,"params":{%q:%q,"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, tc.method, tc.field, tc.selector)
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			r.Header.Set("Mcp-Method", tc.method)
			if withName {
				r.Header.Set("Mcp-Name", tc.selector)
			}
			w := httptest.NewRecorder()
			_, _, accepted := readRemoteEnvelope(w, r, "2026-07-28")
			var reply struct {
				ID    int
				Error struct{ Code int }
			}
			status, code := http.StatusBadRequest, -32020
			if withName {
				status, code = http.StatusNotFound, -32601
			}
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || accepted || w.Code != status || reply.ID != 7 || reply.Error.Code != code {
				t.Fatalf("%s with name=%t: accepted=%t status=%d result=%+v parse=%v", tc.method, withName, accepted, w.Code, reply, err)
			}
		}
	}
}

func TestRemotePOSTMediaAcceptsOrdinaryMCPNegotiation(t *testing.T) {
	for _, accept := range [][]string{
		{"application/json, text/event-stream"},
		{"Application/JSON; charset=utf-8", "text/event-stream"},
		{"*/*"},
	} {
		w := httptest.NewRecorder()
		h := http.Header{"Content-Type": {"application/json; charset=utf-8"}, "Accept": accept}
		if !validateRemotePOSTMedia(w, h) {
			t.Fatalf("ordinary media negotiation: status %d", w.Code)
		}
	}
}

func TestConnectorWorkerChoiceListsOnlyCompleteShortRosters(t *testing.T) {
	for _, tc := range []struct {
		count     int
		truncated bool
		list      bool
	}{{2, false, true}, {20, false, true}, {21, false, false}, {2, true, false}} {
		request := &connectorRequest{}
		for i := 0; i < tc.count; i++ {
			request.binding.Workers = append(request.binding.Workers, fmt.Sprintf("worker-%02d", i))
		}
		request.binding.WorkersTruncated = tc.truncated
		call, err := selectConnectorWorker(request, "")
		var diag *Diagnostic
		if call != nil || !errors.As(err, &diag) || diag.Code != "invalid_arguments" || !strings.Contains(diag.Action, "as_worker") {
			t.Fatalf("selection did not require an explicit worker: %v", err)
		}
		if tc.list {
			if !strings.Contains(diag.Action, strings.Join(request.binding.Workers, ", ")) {
				t.Fatal(diag.Action)
			}
		} else if strings.Contains(diag.Action, "worker-00") || !strings.Contains(diag.Action, "connector_projects") {
			t.Fatal(diag.Action)
		}
	}
}

func TestConnectorWorkerChoiceChecksTheRosterBeforeListingIDs(t *testing.T) {
	request, store := multiProjectUnitAccess()
	store.extra = map[string][]string{"project-one": {"worker-peer"}}
	access, err := store.CurrentConnectorAccess(t.Context(), request.token)
	if err != nil {
		t.Fatal(err)
	}
	request.access = access
	for _, changed := range []bool{false, true} {
		if changed {
			delete(store.extra, "project-one")
		}
		call, err := selectConnectorProject(t.Context(), store, request, "project-one", "")
		if call != nil || err == nil {
			t.Fatalf("missing worker should be refused, got %v", err)
		}
		if listed := bytes.Contains(multiProjectUnitJSON(t, err), []byte("worker-peer")); listed == changed {
			t.Fatalf("worker list after roster change=%v: %v", changed, err)
		}
	}
}
