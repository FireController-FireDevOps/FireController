package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

type ownerManagementInvocation struct {
	spawn                                    workerspawn.Request
	argumentDiagnostic                       *diagnostic
	operation, key, id, file, credentialFile string
	includeEffectiveDefaults                 bool
	includeArchived                          bool
	page                                     client.PageOptions
	label, repository                        string
	policy                                   client.ConfigureReviewPolicyRequest
	execution                                client.ConfigureReviewExecutionRequest
	worker                                   client.CreateWorkerRequest
	create                                   client.CreateProjectRequest
	grant                                    client.GrantProjectCredentialRequest
	add                                      client.AddProjectCredentialRequest
	update                                   client.UpdateProjectCredentialRequest
}

func ownerManagementOperation(operation string) bool {
	switch operation {
	case "reviews policy", "reviews policy-configure", "reviews execution-configure", "workers create", "workers retirement", "workers retire", "credentials grant", "credentials add", "credentials revoke", "credentials update", "projects list", "projects create", "projects archive", "projects restore", "projects delete", "projects repository-set", "credentials list", "credentials label":
		return true
	}
	return false
}
func parseOwnerManagement(operation string, args []string) (*ownerManagementInvocation, bool) {
	in := &ownerManagementInvocation{operation: operation}
	switch operation {
	case "projects list", "projects archive", "projects restore", "projects delete", "projects repository-set", "credentials list", "credentials label":
		return parseProjectLifecycle(in, args)
	}
	if operation == "workers retirement" {
		if len(args) != 1 || !validResourceID(args[0]) {
			return nil, false
		}
		in.id = args[0]
		return in, true
	}
	if operation == "reviews policy" {
		in.includeEffectiveDefaults = len(args) == 1 && args[0] == "--effective-round-defaults"
		return in, len(args) == 0 || in.includeEffectiveDefaults
	}
	positions := []string{}
	values := map[string]string{}
	var permissions, workers, branches []string
	var anyWorker bool
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			positions = append(positions, args[i])
			continue
		}
		if args[i] == "--any-worker" && operation == "credentials grant" && !anyWorker {
			anyWorker = true
			continue
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		switch flag {
		case "--file", "--key", "--name", "--token-sha256", "--credential-file", "--permission", "--connector-worker", "--worker", "--repository", "--handle", "--watch-branch":
		default:
			return nil, false
		}
		if _, ok := values[flag]; ok && flag != "--permission" && !(operation == "credentials add" && flag == "--worker") && flag != "--watch-branch" {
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
		values[flag] = value
		if flag == "--permission" {
			permissions = append(permissions, value)
		} else if flag == "--worker" {
			workers = append(workers, value)
		} else if flag == "--watch-branch" {
			branches = append(branches, value)
		}
	}
	in.key, in.file, in.credentialFile = values["--key"], values["--file"], values["--credential-file"]
	if !validMutationKey(in.key) {
		return nil, false
	}
	allowed := map[string]bool{"--key": true}
	idRequired := operation == "credentials add" || operation == "workers retire" || operation == "credentials revoke" || operation == "credentials update"
	if idRequired {
		if len(positions) != 1 || !validResourceID(positions[0]) {
			return nil, false
		}
		in.id = positions[0]
	} else if len(positions) != 0 {
		return nil, false
	}
	switch operation {
	case "reviews policy-configure", "reviews execution-configure", "credentials update":
		allowed["--file"] = true
		if !filepath.IsAbs(in.file) {
			return nil, false
		}
	case "workers create":
		allowed["--name"] = true
		in.worker.Name = values["--name"]
		if client.ValidateCreateWorker(in.worker) != nil {
			return nil, false
		}
	case "projects create":
		allowed["--name"], allowed["--repository"], allowed["--handle"], allowed["--worker"], allowed["--watch-branch"] = true, true, true, true, true
		in.create = client.CreateProjectRequest{Name: values["--name"], Repository: values["--repository"], Handle: values["--handle"], WorkerName: values["--worker"], WatchedBranches: branches}
		if client.ValidateCreateProject(in.create) != nil {
			return nil, false
		}
	case "credentials add":
		allowed["--permission"], allowed["--worker"] = true, true
		in.add = client.AddProjectCredentialRequest{Permissions: permissions, WorkerIDs: workers}
		if client.ValidateAddProjectCredential(in.id, in.add) != nil {
			return nil, false
		}
	case "credentials grant":
		allowed["--token-sha256"], allowed["--credential-file"], allowed["--permission"] = true, true, true
		allowed["--connector-worker"] = true
		in.grant = client.GrantProjectCredentialRequest{AnyWorker: anyWorker, ConnectorWorkerID: values["--connector-worker"], TokenSHA256: values["--token-sha256"], Permissions: permissions}
		if (in.credentialFile == "") == (in.grant.TokenSHA256 == "") {
			return nil, false
		}
		if in.credentialFile != "" {
			if !filepath.IsAbs(in.credentialFile) {
				return nil, false
			}
			in.grant.TokenSHA256 = strings.Repeat("a", 64)
		}
		if client.ValidateGrantProjectCredential(in.grant) != nil {
			return nil, false
		}
	case "workers retire", "credentials revoke":
	default:
		return nil, false
	}
	for flag := range values {
		if !allowed[flag] {
			return nil, false
		}
	}
	return in, true
}

// parseProjectLifecycle uses the selected binding; no project or worker override
// is accepted. It keeps explicit clear separate from absent or empty label text.
func parseProjectLifecycle(in *ownerManagementInvocation, args []string) (*ownerManagementInvocation, bool) {
	allowed := map[string]bool{}
	switch in.operation {
	case "projects list":
		in.page.Limit = 100
		allowed = map[string]bool{"--archived": true, "--limit": true, "--cursor": true}
	case "credentials list":
		allowed = map[string]bool{"--cursor": true, "--credential-id": true}
	case "projects delete":
		allowed = map[string]bool{"--key": true, "--confirm": true}
	case "projects archive", "projects restore":
		allowed = map[string]bool{"--key": true}
	case "projects repository-set":
		allowed = map[string]bool{"--key": true, "--repository": true}
	case "credentials label":
		allowed = map[string]bool{"--key": true, "--label": true, "--clear": true}
	default:
		return nil, false
	}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			if in.operation != "credentials label" || in.id != "" || !validResourceID(arg) {
				return nil, false
			}
			in.id = arg
			continue
		}
		flag, value, assigned := strings.Cut(arg, "=")
		if !allowed[flag] || seen[flag] {
			return nil, false
		}
		seen[flag] = true
		if flag == "--archived" || flag == "--clear" {
			if assigned {
				return nil, false
			}
			in.includeArchived = flag == "--archived"
			continue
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
		switch flag {
		case "--confirm":
			in.id = value
		case "--credential-id":
			if !validResourceID(value) {
				return nil, false
			}
			in.id = value
		case "--limit":
			limit, err := strconv.Atoi(value)
			if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != value {
				return nil, false
			}
			in.page.Limit = limit
		case "--cursor":
			if len(value) > 4096 || !utf8.ValidString(value) {
				return nil, false
			}
			in.page.Cursor = value
		case "--key":
			if !validMutationKey(value) {
				return nil, false
			}
			in.key = value
		case "--repository":
			in.repository = value
		case "--label":
			in.label = value
		}
	}
	if in.operation == "credentials list" && in.id != "" && in.page.Cursor == "" {
		return nil, false
	}
	if in.operation == "credentials label" && (in.id == "" || seen["--label"] == seen["--clear"] || client.ValidateCredentialLabel(in.id, in.label) != nil) {
		return nil, false
	}
	if in.operation == "projects repository-set" && client.ValidateRepositoryName(in.repository) != nil {
		return nil, false
	}
	if in.operation == "projects delete" && in.id == "" {
		return nil, false
	}
	if allowed["--key"] && !seen["--key"] {
		return nil, false
	}
	return in, true
}

func decodeOwnerJSON(body []byte, out any, required ...string) bool {
	if strictjson.Decode(body, out) != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return false
	}
	for _, raw := range fields {
		if string(raw) == "null" {
			return false
		}
	}
	for _, key := range required {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			return false
		}
	}
	return true
}
func prepareOwnerManagement(ctx context.Context, in *ownerManagementInvocation) error {
	bad := func() error {
		return &client.Error{Code: "invalid_management_input", Message: "Use the declared complete management fields in a bounded owner-private input file.", Action: "Check local help and correct the selected file; no service request was sent.", Status: 400}
	}
	if in.credentialFile != "" {
		rawToken, err := readOwnerPrivateJSON(ctx, in.credentialFile)
		if err != nil && ctx.Err() != nil {
			return err
		}
		if err != nil || len(rawToken) > 4096 {
			return bad()
		}
		token := strings.TrimSpace(string(rawToken))
		if len(token) < 32 || len(token) > 256 {
			return bad()
		}
		for _, r := range token {
			if r < 33 || r > 126 {
				return bad()
			}
		}
		sum := sha256.Sum256([]byte(token))
		in.grant.TokenSHA256 = hex.EncodeToString(sum[:])
	}
	if in.file == "" {
		return nil
	}
	body, err := readOwnerPrivateJSON(ctx, in.file)
	if errors.Is(err, errInvalidOwnerPrivateJSONFile) {
		return bad()
	}
	if err != nil {
		return err
	}
	switch in.operation {
	case "reviews policy-configure":
		if !decodeOwnerJSON(body, &in.policy, "expected_revision", "required_channels", "max_review_files", "paused_channels") || client.ValidateConfigureReviewPolicy(in.policy) != nil {
			return bad()
		}
	case "reviews execution-configure":
		if !decodeOwnerJSON(body, &in.execution, "expected_revision", "capability_id", "mode", "queue", "channels", "paused") || client.ValidateConfigureReviewExecution(in.execution) != nil {
			return bad()
		}
	case "credentials update":
		if !decodeOwnerJSON(body, &in.update, "expected_permissions", "permissions") || client.ValidateUpdateProjectCredential(in.id, in.update) != nil {
			return bad()
		}
	}
	return nil
}
func executeOwnerManagement(ctx, parent context.Context, c *client.Client, in *ownerManagementInvocation, stdout, stderr io.Writer) int {
	var v any
	var err error
	switch in.operation {
	case "reviews policy":
		if in.includeEffectiveDefaults {
			v, err = c.ReadEffectiveReviewPolicy(ctx)
		} else {
			v, err = c.ReviewPolicy(ctx)
		}
	case "reviews policy-configure":
		v, err = c.ConfigureReviewPolicy(ctx, in.key, in.policy)
	case "reviews execution-configure":
		v, err = c.ConfigureReviewExecution(ctx, in.key, in.execution)
	case "workers retirement":
		v, err = c.WorkerRetirement(ctx, in.id)
	case "workers retire":
		v, err = c.RetireWorker(ctx, in.key, in.id)
	case "workers create":
		v, err = c.CreateWorker(ctx, in.key, in.worker)
	case "credentials grant":
		v, err = c.GrantProjectCredential(ctx, in.key, in.grant)
	case "credentials add":
		v, err = c.AddProjectCredential(ctx, in.key, in.id, in.add)
	case "projects create":
		v, err = c.CreateProject(ctx, in.key, in.create)
	case "credentials revoke":
		v, err = c.RevokeProjectCredential(ctx, in.key, in.id)
	case "credentials update":
		v, err = c.UpdateProjectCredential(ctx, in.key, in.id, in.update)
	case "projects list":
		v, err = c.ListProjects(ctx, in.includeArchived, in.page)
	case "projects delete":
		v, err = c.DeleteProject(ctx, in.key, in.id)
	case "projects archive":
		v, err = c.ArchiveProject(ctx, in.key)
	case "projects restore":
		v, err = c.RestoreProject(ctx, in.key)
	case "projects repository-set":
		v, err = c.FollowProjectRepository(ctx, in.key, in.repository)
	case "credentials list":
		v, err = c.ProjectCredentialPage(ctx, in.id, in.page.Cursor)
	case "credentials label":
		v, err = c.LabelProjectCredential(ctx, in.key, in.id, in.label)
	}
	if err != nil {
		return reportClientError(stderr, err, parent)
	}
	if in.operation == "reviews policy" || in.operation == "workers retirement" || in.operation == "projects list" || in.operation == "credentials list" {
		return emit(stdout, stderr, v)
	}
	b, err := json.Marshal(v)
	if err == nil {
		b = append(b, '\n')
		var n int
		n, err = stdout.Write(b)
		if n != len(b) && err == nil {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		return reportDetails(stderr, ExitConfig, diagnostic{Code: "output_failed", Message: "The management receipt could not be written.", Action: "Retain the original request values, idempotency key and selected binding for recovery. Preserve original file contents; for credential grants, the original digest can be reused with --token-sha256.", OutcomeUnknown: true})
	}
	return ExitSuccess
}
