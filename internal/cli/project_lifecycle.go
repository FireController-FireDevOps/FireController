package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
	"github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
)

// lifecycleInvocation covers manager-run project setup and lifecycle:
//
//	projects list [--archived] [--cursor CURSOR]
//	projects create --name TEXT --repository OWNER/REPO [--handle H] [--worker NAME --worker-type temporary|permanent] [--watch-branch B]... --key KEY
//	projects watched-branches [--project ID]
//	projects repository-set --repository OWNER/REPO [--project ID] --key KEY
//	projects work-style [--branch B] [--project ID]
//	projects work-style-set --style S [--amount A] [--branch B] [--change KEY=VALUE]... --basis B [--project ID [--worker W]] --key KEY
//	projects archive|restore [--project ID] --key KEY
//	projects delete --confirm HANDLE [--project ID] --key KEY
//	credentials list [--project ID] [--cursor CURSOR [--credential-id ID]]
//	credentials label CREDENTIAL_ID (--label TEXT | --clear) [--project ID] --key KEY
//	credentials add CREDENTIAL_ID --permission P... [--worker W]... [--project ID] --key KEY
//	workers restore WORKER_ID [--project ID] --key KEY
//	workers wake-clear [WORKER_ID] --key KEY
//	workers wake-claim [WORKER_ID] [--kind K] [--host H] [--target T] [--host-wake] --key KEY
//
// --project addresses another project the same credential manages, such as
// one just created; it sends no acting worker there.
type lifecycleInvocation struct {
	operation, key, id, project, confirm string
	repository                           string
	label, cursor                        string
	archived                             bool
	create                               client.CreateProjectRequest
	claim                                client.WakeLocationClaim
	add                                  client.AddProjectCredentialRequest
	worker                               string
	workStyle                            workstylemodel.SetRequest
}

func lifecycleOperation(operation string) bool {
	switch operation {
	case "projects list", "projects create", "projects watched-branches", "projects repository-set", "projects work-style", "projects work-style-set", "projects archive", "projects restore", "projects delete", "credentials list", "credentials add", "credentials label", "workers restore", "workers wake-clear", "workers wake-claim":
		return true
	}
	return false
}

func parseLifecycle(operation string, args []string) (*lifecycleInvocation, bool) {
	in := &lifecycleInvocation{operation: operation}
	allowed := map[string]bool{"--key": true, "--project": true}
	repeat := map[string]bool{}
	positions := 0
	switch operation {
	case "projects list":
		allowed = map[string]bool{"--archived": true, "--cursor": true}
	case "projects create":
		allowed = map[string]bool{"--key": true, "--name": true, "--repository": true, "--handle": true, "--worker": true, "--worker-type": true, "--watch-branch": true}
		repeat["--watch-branch"] = true
	case "projects watched-branches":
		allowed = map[string]bool{"--project": true}
	case "projects repository-set":
		allowed["--repository"] = true
	case "projects work-style":
		allowed = map[string]bool{"--project": true, "--branch": true}
	case "projects work-style-set":
		allowed["--style"], allowed["--amount"], allowed["--branch"], allowed["--change"], allowed["--basis"], allowed["--worker"] = true, true, true, true, true, true
		repeat["--change"] = true
	case "projects archive", "projects restore":
	case "projects delete":
		allowed["--confirm"] = true
	case "credentials list":
		allowed = map[string]bool{"--project": true, "--cursor": true, "--credential-id": true}
	case "credentials add":
		allowed["--permission"], allowed["--worker"] = true, true
		repeat["--permission"], repeat["--worker"] = true, true
		positions = 1
	case "workers restore":
		positions = 1
	case "credentials label":
		allowed["--label"], allowed["--clear"] = true, true
		positions = 1
	case "workers wake-clear":
		positions = -1
	case "workers wake-claim":
		allowed["--kind"], allowed["--host"], allowed["--target"], allowed["--host-wake"] = true, true, true, true
		positions = -1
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
		if flag == "--archived" || flag == "--clear" || flag == "--host-wake" {
			if assigned {
				return nil, false
			}
			values[flag] = []string{"true"}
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
		values[flag] = append(values[flag], value)
	}
	switch {
	case positions == -1 && len(positional) <= 1:
		if len(positional) == 1 {
			in.id = positional[0]
		}
	case len(positional) != positions:
		return nil, false
	case positions == 1:
		in.id = positional[0]
		if !validResourceID(in.id) {
			return nil, false
		}
	}
	first := func(flag string) string {
		if v := values[flag]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	in.key, in.project, in.confirm = first("--key"), first("--project"), first("--confirm")
	in.archived = first("--archived") == "true"
	if operation == "credentials list" || operation == "projects list" {
		in.id, in.cursor = first("--credential-id"), first("--cursor")
		if len(in.cursor) > 4096 || !utf8.ValidString(in.cursor) || in.id != "" && (!validResourceID(in.id) || in.cursor == "") {
			return nil, false
		}
	}
	if allowed["--key"] && !validMutationKey(in.key) {
		return nil, false
	}
	if in.project != "" && !validResourceID(in.project) {
		return nil, false
	}
	switch operation {
	case "projects create":
		in.create = client.CreateProjectRequest{Name: first("--name"), Repository: first("--repository"), Handle: first("--handle"), WorkerName: first("--worker"), WorkerType: first("--worker-type"), WatchedBranches: values["--watch-branch"]}
		if client.ValidateCreateProject(in.create) != nil {
			return nil, false
		}
	case "projects repository-set":
		in.repository = first("--repository")
		if client.ValidateRepositoryName(in.repository) != nil {
			return nil, false
		}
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
	case "projects delete":
		if in.confirm == "" {
			return nil, false
		}
	case "workers wake-clear", "workers wake-claim":
		if in.project != "" && in.id == "" || in.id != "" && !validResourceID(in.id) {
			return nil, false
		}
		if operation == "workers wake-claim" {
			in.claim = client.WakeLocationClaim{Kind: first("--kind"), Host: first("--host"), Target: first("--target"), HostWake: first("--host-wake") != ""}
			fillWakeClaim(&in.claim)
			// The client refuses a target that is not a chat ID with its own message.
			if workerspawn.WakeTargetProblem(in.claim.Kind, in.claim.Target) == "" && client.ValidateWakeLocationClaim(in.claim) != nil {
				return nil, false
			}
		}
	case "credentials label":
		in.label = first("--label")
		if (in.label == "") == (first("--clear") == "") || client.ValidateCredentialLabel(in.id, in.label) != nil {
			return nil, false
		}
	case "credentials add":
		in.add = client.AddProjectCredentialRequest{Permissions: values["--permission"], WorkerIDs: values["--worker"]}
		if client.ValidateAddProjectCredential(in.id, in.add) != nil {
			return nil, false
		}
	}
	return in, true
}

// fillWakeClaim takes what a claim leaves out from the chat it runs in. Codex
// and Claude Code both put the chat's own ID in its shell environment, so an
// agent need not copy it. A shell holding both IDs, such as one runtime started
// from the other, must name the kind.
func fillWakeClaim(claim *client.WakeLocationClaim) {
	ids := map[string]string{"codex": os.Getenv("CODEX_THREAD_ID"), "claude": os.Getenv("CLAUDE_CODE_SESSION_ID")}
	if claim.Kind == "" && claim.Target == "" {
		if (ids["codex"] == "") == (ids["claude"] == "") {
			return
		}
		claim.Kind = "codex"
		if ids["codex"] == "" {
			claim.Kind = "claude"
		}
	}
	if claim.Target == "" {
		claim.Target = ids[claim.Kind]
	}
	if claim.Host == "" && (claim.Kind == "codex" || claim.Kind == "claude") {
		claim.Host, _ = os.Hostname()
	}
}

func executeLifecycle(ctx, parent context.Context, c *client.Client, in *lifecycleInvocation, stdout, stderr io.Writer) int {
	target := c
	if in.project != "" {
		var err error
		if target, err = c.ForProjectWorker(in.project, in.worker); err != nil {
			return reportClientError(stderr, err, parent)
		}
	}
	var v any
	var err error
	switch in.operation {
	case "projects list":
		v, err = c.ListProjects(ctx, in.archived, client.PageOptions{Limit: 100, Cursor: in.cursor})
	case "projects create":
		v, err = c.CreateProject(ctx, in.key, in.create)
	case "projects watched-branches":
		v, err = target.WatchedBranches(ctx)
	case "projects repository-set":
		v, err = target.FollowProjectRepository(ctx, in.key, in.repository)
	case "projects work-style":
		v, err = target.WorkStyle(ctx, in.workStyle.Branch)
	case "projects work-style-set":
		v, err = target.SetWorkStyle(ctx, in.key, in.workStyle)
	case "projects archive":
		v, err = target.ArchiveProject(ctx, in.key)
	case "projects restore":
		v, err = target.RestoreProject(ctx, in.key)
	case "projects delete":
		v, err = target.DeleteProject(ctx, in.key, in.confirm)
	case "credentials list":
		v, err = target.ProjectCredentialPage(ctx, in.id, in.cursor)
	case "credentials add":
		v, err = target.AddProjectCredential(ctx, in.key, in.id, in.add)
	case "credentials label":
		v, err = target.LabelProjectCredential(ctx, in.key, in.id, in.label)
	case "workers restore":
		v, err = target.RestoreWorker(ctx, in.key, in.id)
	case "workers wake-claim":
		if in.id != "" {
			v, err = target.ClaimWakeLocation(ctx, in.key, in.claim, in.id)
		} else {
			v, err = c.ClaimWakeLocation(ctx, in.key, in.claim)
		}
	case "workers wake-clear":
		if in.id != "" {
			v, err = target.ClearWakeLocation(ctx, in.key, in.id)
		} else {
			v, err = c.ClearWakeLocation(ctx, in.key)
		}
	}
	if err != nil {
		return reportClientError(stderr, err, parent)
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
		return reportDetails(stderr, ExitConfig, diagnostic{Code: "output_failed", Message: "The result could not be written.", Action: "Retain the exact request, binding and key; repeat the same key to read its receipt.", OutcomeUnknown: true})
	}
	return ExitSuccess
}

func lifecycleHelp(operation string) (operationHelpResponse, bool) {
	out := operationHelpResponse{Usage: "<bound launcher> " + operation, Required: []string{}, Optional: []string{}, Documentation: "docs/project-lifecycle.md",
		Semantics: []string{"Project manager operations with your own credential. --project PROJECT_ID addresses another project you manage (such as one you just created) without an acting worker there.", "Retain the exact request and key after an unknown outcome; repeating the same key returns the original receipt."}}
	project := "--project PROJECT_ID (default: the bound project)"
	switch operation {
	case "projects help":
		out.Usage = "<bound launcher> projects help"
		out.Optional = []string{"projects list --help", "projects create --help", "projects watched-branches --help", "projects repository-set --help", "projects work-style --help", "projects work-style-set --help", "projects archive --help", "projects restore --help", "projects delete --help"}
	case "projects list":
		out.Usage += " [--archived] [--cursor CURSOR]"
		out.Optional = []string{"--archived (include archived projects)", "--cursor CURSOR (next page with the same archive filter)"}
		out.Semantics = []string{"Projects your credential can read; the instance administrator sees all. Archived projects are hidden unless --archived."}
	case "projects create":
		out.Usage += " --name TEXT --repository OWNER/REPO [--handle HANDLE] [--worker NAME --worker-type temporary|permanent] [--watch-branch BRANCH]... --key KEY"
		out.Required = []string{"--name TEXT", "--repository OWNER/REPO (GitHub)", "--key KEY"}
		out.Optional = []string{"--handle HANDLE (lowercase, digits and -)", "--worker NAME --worker-type temporary|permanent (create the first worker too)", "--watch-branch BRANCH (repeat; usually main and develop: a red head CI alerts the operators)"}
		out.Semantics = append(out.Semantics, "Needs a credential that manages a project (not a connector). Your credential becomes a manager of the new project. One repository belongs to one project: an archived project keeps its repository; delete it to reuse the repository.")
	case "projects watched-branches":
		out.Usage += " [--project PROJECT_ID]"
		out.Optional = []string{project}
		out.Semantics = []string{"The branches whose head CI the instance health monitor watches. Change them with fc settings set settings.ci.watched_branches."}
		out.Documentation = "docs/instance-health.md"
	case "projects repository-set":
		out.Usage += " --repository OWNER/REPO [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"--repository OWNER/REPO (the new GitHub name)", "--key KEY"}, []string{project}
		out.Semantics = append(out.Semantics, "Project manager: after a GitHub transfer or rename, record the repository's new name. The server verifies it is the same repository ID; a different repository is refused.")
	case "projects work-style":
		out.Usage += " [--branch BRANCH] [--project PROJECT_ID]"
		out.Optional = []string{"--branch BRANCH (the branch agents push to, for develop)", project}
		out.Semantics = []string{"The answers to \"How do you want to work?\": each way of working with its settings and AGENTS.md lines, the review amounts, the closest to the current settings, and the one the repository suggests. Changes nothing."}
		out.Documentation = "docs/work-styles.md"
	case "projects work-style-set":
		out.Usage += " --style jobs|simple|stacked|develop [--amount light|standard|thorough] [--branch BRANCH] [--change KEY=VALUE]... --basis BASIS [--project PROJECT_ID [--worker WORKER_ID]] --key KEY"
		out.Required = []string{"--style", "--amount (except for jobs)", "--basis BASIS (from projects work-style)", "--key KEY"}
		out.Optional = []string{"--branch BRANCH (develop only)", "--change KEY=VALUE (repeat; use this value instead of the preset's)", "--worker WORKER_ID (with --project: start automatic reviews as this worker of that project)", project}
		out.Semantics = append(out.Semantics, "Saves every setting the user's choice changes, or none. On a new project it also sets PR reviews up.")
		out.Documentation = "docs/work-styles.md"
	case "projects archive":
		out.Usage += " [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"--key KEY"}, []string{project}
		out.Semantics = append(out.Semantics, "Hide the project and make it read-only for everyone, keeping all data and its repository. Restore undoes it.")
	case "projects restore":
		out.Usage += " [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"--key KEY"}, []string{project}
		out.Semantics = append(out.Semantics, "Make an archived project visible and writable again.")
	case "projects delete":
		out.Usage += " --confirm HANDLE [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"--confirm HANDLE (the project's handle)", "--key KEY"}, []string{project}
		out.Semantics = append(out.Semantics, "Permanent. The server first writes a full database snapshot (newest five kept in the data directory under project-deletions/), then removes every record of the project and frees its repository. Credentials left with no project are revoked.")
	case "credentials list":
		out.Usage += " [--project PROJECT_ID] [--cursor CURSOR [--credential-id ID]]"
		out.Optional = []string{project, "--cursor CURSOR", "--credential-id ID (requires that item's other_projects_cursor)"}
		out.Semantics = []string{"Lists one page of active credential grants. Use the page cursor for more grants; pass a credential ID and its other_projects_cursor for more shared projects."}
	case "credentials add":
		out.Usage += " CREDENTIAL_ID --permission read [--permission write|manage] [--worker WORKER_ID|*]... [--project PROJECT_ID] --key KEY"
		out.Required = []string{"CREDENTIAL_ID (from credentials list in a project you manage)", "--permission (repeat)", "--key KEY"}
		out.Optional = []string{"--worker WORKER_ID or * (required for a connector: the workers it may act as here; a login that names no worker needs * for read and write)", project}
		out.Semantics = append(out.Semantics, "Give an existing login or connector (including an OAuth app) access to this project, keeping its token. Allowed for your own credential or one in another project you manage. manage implies read/write. Manage also lets it give others access, and archive or delete this project. A browser sign-in picks up the new project after signing in again; a connector sees it on its next call.")
	case "credentials label":
		out.Usage += " CREDENTIAL_ID (--label TEXT | --clear) [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"CREDENTIAL_ID", "--label TEXT (1-80 characters) or --clear", "--key KEY"}, []string{project}
		out.Semantics = append(out.Semantics, "Project manager: name a login or connector that has access here so it can be told apart in credentials list and the Access panel. The label is shared across projects and grants nothing.")
	case "workers restore":
		out.Usage += " WORKER_ID [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"WORKER_ID", "--key KEY"}, []string{project}
		out.Semantics = append(out.Semantics, "Project writer: undo a worker retirement if no active worker has its name.")
	case "workers wake-claim":
		out.Usage += " [WORKER_ID] [--kind codex|claude|routine] [--host HOST] [--target TARGET] [--host-wake] [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"--key KEY"}, []string{"--kind codex|claude|routine and --target (default: the Codex or Claude Code chat this command runs in; a routine needs both, with its trig_ ID)", "--host HOST (default: this machine's hostname; omitted for routine)", "WORKER_ID (default: the bound worker; required with --project)", "--host-wake (accepted and ignored: a worker's own Codex claim is served to host wake helpers automatically)", project}
		out.Semantics = []string{"Project writer: say which chat this worker's agent lives in, so the local wake helper wakes it. Run it in that chat's own shell with only --key and it reads the chat ID itself. The newest claim wins. See docs/worker-wake.md."}
		out.Documentation = "docs/worker-wake.md"
	case "workers wake-clear":
		out.Usage += " [WORKER_ID] [--project PROJECT_ID] --key KEY"
		out.Required, out.Optional = []string{"--key KEY"}, []string{"WORKER_ID (default: the bound worker; required with --project)", project}
		out.Semantics = []string{"Project writer: remove a worker's wake claim so wakes stop until the next claim. See docs/worker-wake.md."}
		out.Documentation = "docs/worker-wake.md"
	default:
		return operationHelpResponse{}, false
	}
	return out, true
}
