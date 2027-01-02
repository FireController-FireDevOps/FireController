package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/buildinfo"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/removed"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	useguidance "github.com/FireController-FireDevOps/FireController/skills/firecontroller-use"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Quiet waits are finite and share the CLI result-wait ceiling.
const maxToolWaitSeconds = 900

// Actions has a separate policy ceiling. After bootstrap, fit the
// quiet interval to the remaining request deadline for either ceiling,
// reserving Actions service setup and the final diagnostic read.
const mcpWaitCeilingSeconds = 90

func toolWaitCeiling(name string) int {
	if name == "actions_run_read" {
		return mcpActionsWaitCeilingSeconds
	}
	return mcpWaitCeilingSeconds
}

// MCP waits whose shared client default is longer start at the MCP ceiling.
func toolWaitDefault(clientDefault int) int { return min(clientDefault, mcpWaitCeilingSeconds) }

// capToolWait shortens an in-range wait_seconds above the MCP ceiling and
// returns the requested value; out-of-range values reach the parser unchanged.
func capToolWait(ceiling int, raw json.RawMessage) (json.RawMessage, int) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields["wait_seconds"] == nil {
		return raw, 0
	}
	var requested int
	if json.Unmarshal(fields["wait_seconds"], &requested) != nil || requested <= ceiling || requested > maxToolWaitSeconds {
		return raw, 0
	}
	// Re-encoding a map would hide duplicate arguments from the tool parser.
	if strictjson.Validate(raw) != nil {
		return raw, 0
	}
	fields["wait_seconds"] = json.RawMessage(fmt.Sprint(ceiling))
	capped, err := json.Marshal(fields)
	if err != nil {
		return raw, 0
	}
	return capped, requested
}

// noteWaitCap adds wait_capped to a successful object result so the caller
// knows the wait was shortened and calls again rather than assuming it ran.
func noteWaitCap(response *mcp.CallToolResult, requested, ceiling int) *mcp.CallToolResult {
	if response == nil || response.IsError || requested == 0 {
		return response
	}
	data, err := json.Marshal(response.StructuredContent)
	var fields map[string]any
	if err != nil {
		return response
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&fields) != nil || fields == nil {
		return response
	}
	fields["wait_capped"] = map[string]any{"requested_seconds": requested, "applied_seconds": ceiling, "next_action": fmt.Sprintf("MCP applies a policy ceiling of %d seconds (applied_seconds); the remaining caller deadline can shorten the forwarded wait further. If nothing changed, call again with the returned cursor, observation_key or original read identity to keep waiting, or run the CLI wait (up to %d seconds) in a background shell.", ceiling, maxToolWaitSeconds)}
	return result(fields, false)
}

type arguments struct {
	workStyle                  workStyleArguments
	pagePicture                pagepicturemodel.Request
	file                       client.AddJobFileRequest
	actionsDiagnostic          client.ActionsDiagnosticOptions
	actionsRunDiagnostic       client.ActionsRunDiagnosticOptions
	actionsJobLog              client.ActionsJobLogOptions
	following                  client.ConfigureReviewFollowingRequest
	includeRetired             bool
	workerView                 string
	ownerManagement            *ownerManagementInvocation
	existingManagement         *existingManagementArgs
	subagentRecord             client.SubagentRecordRequest
	subagentUpdate             client.SubagentUpdateRequest
	queueChange                client.ReviewQueueChange
	reviewActiveQueue          bool
	summary                    client.SetJobSummaryRequest
	reviewRun                  client.ReviewRunRequest
	decisionBefore             int64
	roundChannel               string
	roundControl               client.ConfigureReviewRoundControlRequest
	notes                      *noteToolCall
	health                     *healthToolCall
	projectMap                 *projectMapToolCall
	reviewCheckpoint           client.ReviewCheckpointRequest
	reviewCheckpointRecovery   client.ReviewCheckpointRecovery
	limit                      int
	waitMS                     int
	messageWaitSeconds         int
	cursor, worker, status, id string
	jobRevision                int64
	unread, unack, newest      bool
	snapshot                   string
	pullNumber                 int64
	key                        string
	create                     client.CreateJobRequest
	send                       client.SendMessageRequest
	closeReason                string
	patch                      client.UpdateJobRequest
	checklist                  client.ReplaceChecklistRequest
	checklistItem              client.UpdateChecklistItemRequest
	ask                        client.AskJobQuestionRequest
	question                   client.UpdateJobQuestionRequest
	itemID                     string
	primary                    client.ReplacePrimaryJobRequest
	pause                      client.ReplaceWorkerPauseRequest
	wakeLocation               client.WakeLocationClaim
	messageIDs                 []string
	roleBrief                  client.ReplaceRoleBriefRequest
	setting                    settingsmodel.SetRequest
	settingProject             string
	role                       string
	roleSet                    client.SetProjectRoleRequest
	reviewRoute                client.ReviewRouteRequest
	reviewRouteDecision        client.ReviewRouteDecisionRequest
	reviewRouteEntry           client.ReviewRouteEntryRequest
	reviewRouteFix             client.ReviewRouteFixRequest
	reviewDecision             client.ReviewDecisionRequest
	reviewFix                  client.ReviewFixRequest
	reviewFixCorrection        client.ReviewFixCorrectionRequest
	reviewOperationalFix       client.ReviewOperationalFixRequest
	reviewDecisionBatch        client.ReviewDecisionBatchRequest
	reviewFixBatch             client.ReviewFixBatchRequest
	externalHostedSettlement   client.ExternalHostedSettlementRequest
	operationStatus            *operationStatusInput
	reviewFinalize             client.ReviewFinalizeRequest
	reviewRequest              client.ReviewRequest
	reviewSource               client.ReviewSourceRequest
	reviewSourceWait           int
	reviewCIDiagnostics        bool
	evidenceView               client.ReviewEvidenceViewOptions
	ciWatchTargets             []client.CIWatchTarget
	reviewActivity             client.ReviewActivityOptions
	fleetWakeReport            client.FleetWakeReportOptions
	reviewDeferred             client.ReviewDeferredOptions
	projectStatus              *projectStatusCall
	search                     client.SearchOptions
	reviewPullScheduling       client.ConfigureReviewPullSchedulingRequest
	queuePriority              client.ReviewQueuePriorityChange
	reviewOperations           client.ReviewOperationsOptions
	reviewWatch                client.ReviewWatchOptions
}
type definition struct {
	name, description string
	schema            map[string]any
}

func boundServer(binding profile.Binding) *mcp.Server {
	return toolServer(binding, nil)
}

func toolServer(stdioBinding profile.Binding, remote *remoteMCP) *mcp.Server {
	return connectorToolServer(stdioBinding, remote, false, false)
}

// connectorToolServer builds one catalog. A multi-project connection adds the
// required project selector; a connection that may act as several workers adds
// the as_worker selector and connector_projects.
func connectorToolServer(stdioBinding profile.Binding, remote *remoteMCP, multiProject, multiWorker bool) *mcp.Server {
	options := &mcp.ServerOptions{
		Instructions: useguidance.MCPInstructions(),
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		PageSize:     128,
	}
	if remote != nil {
		options.SupportedProtocolVersions = remoteProtocolVersions
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "firecontroller", Version: Version}, options)
	definitions := append(toolDefinitions(), checkpointDefinitions()...)
	definitions = append(definitions, jobRevisionDefinition())
	definitions = append(definitions, roundControlDefinitions()...)
	definitions = append(definitions, reviewRunDefinitions()...)
	definitions = append(definitions, jobProgressDefinitions()...)
	definitions = append(definitions, jobQuestionDefinitions()...)
	definitions = append(definitions, jobFileDefinitions()...)
	definitions = append(definitions, jobSummaryDefinitions()...)
	definitions = append(definitions, primaryJobDefinitions()...)
	definitions = append(definitions, workerPauseDefinitions()...)
	definitions = append(definitions, wakeLocationDefinitions()...)
	definitions = append(definitions, noteDefinitions()...)
	definitions = append(definitions, projectMapDefinitions()...)
	definitions = append(definitions, messageWaitDefinition())
	definitions = append(definitions, ciWatchDefinition())
	definitions = append(definitions, fleetWakeReportDefinition(), reviewActivityDefinition(), reviewDeferredDefinition(), hostedUnreadDefinition(), searchDefinition(), pagePictureDefinition())
	definitions = append(definitions, actionsDiagnosticDefinition(), actionsRunDiagnosticDefinition(), actionsJobLogDefinition())
	definitions = append(definitions, reviewSchedulingDefinitions()...)
	definitions = append(definitions, queuePriorityDefinitions()...)
	definitions = append(definitions, operationListDefinition(), reviewWatchDefinition())
	definitions = append(definitions, jobStatusDefinitions()...)
	definitions = append(definitions, settingDefinitions()...)
	definitions = append(definitions, workStyleDefinitions()...)
	definitions = append(definitions, healthDefinitions()...)
	definitions = append(definitions, projectStatusDefinitions()...)
	definitions = append(definitions, reviewBatchDefinitions()...)
	definitions = append(definitions, externalHostedSettlementDefinition())
	definitions = append(definitions, subagentDefinitions()...)
	definitions = append(definitions, queueChangeDefinitions()...)
	definitions = append(definitions, followingDefinitions()...)
	definitions = append(definitions, ownerManagementDefinitions()...)
	definitions = append(definitions, existingManagementDefinitions()...)
	if multiProject {
		for i, tool := range definitions {
			definitions[i] = multiProjectDefinition(tool)
		}
	}
	if multiWorker {
		for i, tool := range definitions {
			definitions[i] = actingWorkerDefinition(tool)
		}
	}
	if multiProject || multiWorker {
		definitions = append(definitions, connectorProjectsDefinition())
	}
	known := make(map[string]bool)
	handlers := make(map[string]mcp.ToolHandler)
	transports := sessionTransports{pools: make(map[*mcp.ServerSession]*client.TransportPool)}
	updates := newClientUpdateNotice()
	for _, tool := range definitions {
		known[tool.name] = true
		policy, ok := permissions.MCP(tool.name)
		if !ok {
			panic("mcpadapter: missing permission for " + tool.name)
		}
		write := settingWrite(tool.name) || healthWrite(tool.name) || reviewSchedulingWrite(tool.name) || projectMapWrite(tool.name) || noteWrite(tool.name) || tool.name == "worker_pause_replace" || tool.name == "worker_wake_location_claim" || tool.name == "worker_role_replace" || tool.name == "project_role_set" || checkpointWrite(tool.name) || mutationTool(tool.name) || tool.name == "review_request" || tool.name == "review_source_refresh"
		write = write || tool.name == workStyleSet || tool.name == "inbox_thread" || tool.name == "inbox_message_read"
		if policy.ReadOnly == write {
			panic("mcpadapter: mismatched read-only annotation for " + tool.name)
		}
		openWorld := tool.name == "project_repository_set" || tool.name == "worker_spawn" || tool.name == "health_test_push" || tool.name == "review_pull_scheduling_update" || checkpointWrite(tool.name) || tool.name == "review_start" || tool.name == "review_request" || tool.name == "review_source_refresh" || tool.name == "actions_liveness_read" || tool.name == "actions_run_read" || tool.name == "actions_job_log_read" || tool.name == "wait_for_ci"
		destructive := settingWrite(tool.name) || reviewSchedulingWrite(tool.name) || existingManagementDestructive(tool.name) || ownerManagementDestructive(tool.name) || tool.name == "review_queue_move" || tool.name == "review_queue_remove" || tool.name == "review_subagent_update" || tool.name == "review_rounds_configure" || tool.name == "worker_pause_replace" || tool.name == "job_primary_replace" || tool.name == "map_entry_replace" || tool.name == "map_entry_update" || tool.name == "job_workstream_replace" || tool.name == "note_update" || tool.name == "job_update" || tool.name == "job_summary_set" || tool.name == "job_checklist_replace" || tool.name == "job_checklist_item_update" || tool.name == jobQuestionUpdateTool || tool.name == jobFileRemoveTool || reviewBatchTool(tool.name) || tool.name == externalHostedSettlementTool || tool.name == "review_finding_decide" || tool.name == "review_finding_fix" || tool.name == "review_finding_operational_fix" || tool.name == "review_finding_route" || tool.name == "review_route_create" || tool.name == "review_route_decide" || tool.name == "review_route_fix"
		destructive = destructive || tool.name == workStyleSet || tool.name == "review_queue_reorder" || tool.name == queuePrioritySet || tool.name == "review_finding_correct_fix"
		handler := func(ctx context.Context, request *mcp.CallToolRequest) (response *mcp.CallToolResult, protocolErr error) {
			defer func() { updates.Apply(response) }()
			var args arguments
			var err error
			raw := request.Params.Arguments
			var project, actingWorker string
			if multiProject && tool.name != connectorProjectsTool {
				raw, project, err = selectedConnectorProjectArguments(raw)
				if err != nil {
					return resultFailure(err), nil
				}
			}
			if multiWorker && tool.name != connectorProjectsTool {
				raw, actingWorker, err = selectedConnectorArgument(raw, "as_worker", false)
				if err != nil {
					return resultFailure(err), nil
				}
			}
			ceiling := toolWaitCeiling(tool.name)
			var requestedWait int
			if tool.name != "actions_run_read" {
				raw, requestedWait = capToolWait(ceiling, raw)
			}
			raw = restoreIDPrefixes(tool.schema, raw)
			if tool.name == connectorProjectsTool {
				// Reuse the existing strict zero-argument contract.
				args, err = parseArguments("context", raw)
			} else if projectMapTool(tool.name) {
				args, err = projectMapArguments(tool.name, raw)
			} else if tool.name == "wait_for_messages" {
				args, err = messageWaitArguments(raw)
			} else if noteTool(tool.name) {
				args, err = noteArguments(tool.name, raw)
			} else if healthTool(tool.name) {
				args, err = healthArguments(tool.name, raw)
			} else if workerPauseTool(tool.name) {
				args, err = workerPauseArguments(tool.name, raw)
			} else if wakeLocationTool(tool.name) {
				args, err = wakeLocationArguments(tool.name, raw)
			} else {
				args, err = parseArguments(tool.name, raw)
			}
			if err != nil {
				return resultFailure(explainInvalidArguments(err, tool.schema, raw)), nil
			}
			if tool.name == "actions_run_read" {
				args, requestedWait = capParsedToolWait(tool.name, args)
			}
			if requestedWait > 0 {
				defer func() { response = noteWaitCap(response, requestedWait, ceiling) }()
			}
			binding := stdioBinding
			var connector *connectorRequest
			if remote != nil {
				connector, _ = ctx.Value(connectorRequestKey{}).(*connectorRequest)
				if connector == nil {
					return resultFailure(connectorAccessChanged(false)), nil
				}
				if tool.name == connectorProjectsTool {
					value, err := connectorProjectCatalog(ctx, remote.store, connector)
					if err != nil {
						return resultFailure(err), nil
					}
					return result(value, false), nil
				}
				if multiProject {
					connector, err = selectConnectorProject(ctx, remote.store, connector, project)
					if err != nil {
						return resultFailure(err), nil
					}
				}
				connector, err = selectConnectorWorker(connector, actingWorker)
				if err != nil {
					return resultFailure(err), nil
				}
				binding.Context = connector.identity
			}
			if tool.name == "context" {
				if connector != nil {
					if err := reauthorizeConnector(ctx, remote.store, connector.token, connector.binding); err != nil {
						return resultFailure(connectorRecheckFailure(err, false)), nil
					}
				}
				return result(struct {
					profile.Context
					buildinfo.Connection
				}{binding.Context, buildinfo.ConnectionInfo(Version)}, false), nil
			}
			timeout, admission := toolWaitBudgets(tool.name, args)
			ctx, cancel := toolCallContext(ctx, connector, timeout)
			defer cancel()
			var service *client.Client
			if remote == nil {
				service, err = transports.newClient(ctx, binding, request.Session)
			} else {
				stop := context.AfterFunc(connector.lifetime, cancel)
				defer stop()
				if slots := remote.waitPool(tool.name, admission, args.waitMS > 0); slots != nil {
					select {
					case slots <- struct{}{}:
						defer func() { <-slots }()
					default:
						return resultFailure(remoteWaitOverloaded(tool.name)), nil
					}
				}
				service, err = client.NewConnector(ctx, connector.identity, remote.destination, connector.token, remote.pool)
			}
			if err != nil {
				return resultFailure(err), nil
			}
			defer service.Close()
			args = fitReviewWait(ctx, tool.name, args)
			options := client.PageOptions{Limit: args.limit, Cursor: args.cursor}
			var value any
			if existingManagementTool(tool.name) {
				value, err = executeExistingManagement(ctx, service, args.existingManagement)
			} else if projectStatusTool(tool.name) {
				value, err = executeProjectStatusTool(ctx, service, args.projectStatus)
			} else if healthTool(tool.name) {
				value, err = executeHealthTool(ctx, service, args.health)
			} else {
				switch tool.name {
				case externalHostedSettlementTool:
					value, err = service.SettleExternalHosted(ctx, args.key, args.pullNumber, args.externalHostedSettlement)
				case "review_subagent_record":
					value, err = service.RecordSubagentReview(ctx, args.subagentRecord, args.key)
				case "review_subagent_read":
					value, err = service.ReadSubagentReview(ctx, args.id)
				case "review_subagent_update":
					value, err = service.UpdateSubagentReview(ctx, args.id, args.subagentUpdate, args.key)
				case "review_start":
					var result client.ReviewRunResult
					result, err = service.RunReview(ctx, args.key, args.reviewRun, args.reviewSourceWait)
					value = client.AgentReviewRunResult(result)
				case "review_selection_read":
					var selection client.ReviewRunState
					selection, err = service.WaitReviewSelection(ctx, args.id, args.reviewSourceWait)
					value = client.AgentReviewSelection(selection)
				case "review_rounds_read":
					value, err = service.ReviewRoundControl(ctx, args.pullNumber, args.roundChannel)
				case "review_rounds_configure":
					value, err = service.ConfigureReviewRoundControl(ctx, args.pullNumber, args.roundChannel, args.key, args.roundControl)
				case "map_overview_read", "map_entry_create", "map_entry_replace", "map_entry_update", "map_entry_list", "map_entry_read", "map_entry_history", "map_entry_revision_read", "job_workstream_read", "job_workstream_replace", "job_workstream_history":
					value, err = executeProjectMapTool(ctx, service, args.projectMap)
				case "wait_for_messages":
					value, err = service.WaitForMessages(ctx, args.cursor, args.limit, args.messageWaitSeconds)
				case "note_create", "note_update", "note_read", "note_list", "note_history", "note_revision_read":
					value, err = executeNoteTool(ctx, service, args.notes)
				case "presentation_read":
					value, err = service.Presentation(ctx)
				case "doctor":
					var pause client.WorkerPause
					if pause, err = service.WorkerPause(ctx); err == nil {
						var brief *client.RoleBrief
						if brief, err = service.DoctorRoleBrief(ctx); err != nil {
							break
						}
						value = struct {
							profile.Context
							Verified bool `json:"verified"`
							buildinfo.Connection
							WorkerPause client.WorkerPause `json:"worker_pause"`
							RoleBrief   *client.RoleBrief  `json:"role_brief,omitempty"`
						}{service.Identity(), true, buildinfo.ConnectionInfo(Version), pause, brief}
					}
				case "review_queue_add", "review_queue_move", "review_queue_remove", "review_queue_restore", "review_queue_reorder":
					value, err = service.ChangeReviewQueue(ctx, strings.TrimPrefix(tool.name, "review_queue_"), args.key, args.queueChange)
				case queuePriorityRead:
					value, err = service.ReadReviewQueuePriority(ctx)
				case queuePrioritySet:
					value, err = service.SetReviewQueuePriority(ctx, args.key, args.queuePriority)
				case "review_following_read":
					value, err = service.ReviewFollowing(ctx, args.pullNumber)
				case "review_following_update":
					value, err = service.ConfigureReviewFollowing(ctx, args.key, args.pullNumber, args.following)
				case "review_operation_control", "review_policy_read", "review_execution_configure", "review_attempt_settle", "review_hosted_recover", "review_hosted_release", "review_ci_pass", "review_record_holds", "review_record_fix", "worker_create", "worker_spawn", "worker_startup_receipt", "worker_retirement_read", "worker_retire", "worker_rename", "worker_type_set", "project_repository_set", "project_credential_grant", "project_credential_revoke", "project_credential_update", "project_list", "project_create", "project_archive", "project_restore", "project_delete", "project_credentials_list", "project_credential_add", "project_credential_label", "worker_restore", "worker_wake_location_clear", "project_watched_branches_read":
					value, err = executeOwnerManagement(ctx, service, args.ownerManagement)
				case "review_execution_read":
					value, err = service.ReviewExecutionWithScheduling(ctx)
				case "review_operation_read":
					value, err = executeOperationStatus(ctx, service, args.operationStatus)
				case "review_operations_list":
					value, err = service.ReviewOperations(ctx, args.reviewOperations)
				case "wait_for_reviews":
					value, err = service.WatchReviews(ctx, args.reviewWatch, args.reviewSourceWait)
				case "review_request":
					var result client.ReviewRequestResult
					result, err = service.RequestReview(ctx, args.key, args.reviewRequest, args.reviewSourceWait)
					value = client.AgentReviewRequestResult(result)
				case "review_checkpoint_publish":
					value, err = service.RequestReviewCheckpoint(ctx, args.key, args.reviewCheckpoint, args.reviewSourceWait)
				case "review_checkpoint_read":
					value, err = service.ReviewCheckpointPublication(ctx, args.id)
				case "review_checkpoint_recover":
					value, err = service.RecoverReviewCheckpoint(ctx, args.key, args.id, args.reviewCheckpointRecovery, args.reviewSourceWait)
				case "review_source_refresh":
					var result client.ReviewSourceResult
					result, err = service.RefreshReviewSource(ctx, args.key, args.reviewSource, args.reviewSourceWait)
					value = client.AgentReviewSourceResult(result)
				case "review_source_refresh_read":
					var operation client.ReviewSourceOperation
					operation, err = service.ReviewSourceOperation(ctx, args.id)
					value = client.AgentReviewSourceOperation(operation)
				case "review_source_policy_assess":
					var assessment client.ReviewSourcePolicyAssessment
					assessment, err = service.ReviewSourcePolicyAssessment(ctx, args.pullNumber)
					value = client.AgentReviewSourcePolicy(assessment)
				case "review_source_readiness":
					var assessment client.ReviewSourceReadinessAssessment
					assessment, err = service.ReviewSourceReadiness(ctx, args.pullNumber)
					value = client.AgentReviewReadiness(assessment)
				case "review_source_ci_assess":
					var assessment client.ReviewSourceCIAssessment
					if args.reviewCIDiagnostics {
						assessment, err = service.ReviewSourceCIDiagnostics(ctx, args.pullNumber)
					} else {
						assessment, err = service.ReviewSourceCIAssessment(ctx, args.pullNumber)
					}
					value = client.AgentReviewCI(assessment)
				case workStyleRead, workStyleSet:
					value, err = runWorkStyle(ctx, service, tool.name, args.workStyle)
				case pagePictureTool:
					value, err = service.PagePicture(ctx, args.pagePicture)
				case "actions_run_read":
					value, err = service.ActionsRun(ctx, args.actionsRunDiagnostic)
				case "actions_job_log_read":
					value, err = service.ActionsJobLog(ctx, args.actionsJobLog)
				case "actions_liveness_read":
					value, err = service.ActionsLiveness(ctx, args.actionsDiagnostic)
				case "fleet_wake_report":
					value, err = service.FleetWakeReport(ctx, args.fleetWakeReport)
				case "review_activity_read":
					value, err = service.ReviewActivity(ctx, args.reviewActivity)
				case "project_search":
					value, err = service.Search(ctx, args.search)
				case "review_deferred_list":
					value, err = service.ReviewDeferred(ctx, args.reviewDeferred)
				case "review_hosted_unread_read":
					value, err = service.HostedUnreadComments(ctx, args.id)
				case "review_selection_decision_history":
					value, err = service.ReviewSelectionDecisionHistory(ctx, args.roundChannel, args.decisionBefore, args.limit)
				case "review_lane_diagnostic":
					value, err = service.ReviewLaneDiagnostic(ctx, args.roundChannel)
				case "review_scheduling_read":
					value, err = service.ReviewScheduling(ctx)
				case "review_pull_scheduling_read":
					value, err = service.ReviewPullScheduling(ctx, args.pullNumber)
				case "review_pull_scheduling_update":
					value, err = service.ConfigureReviewPullScheduling(ctx, args.key, args.pullNumber, args.reviewPullScheduling)
				case "wait_for_ci":
					var watch client.CIWatchResult
					watch, err = service.WatchCIWithFailedJobs(ctx, args.ciWatchTargets, args.reviewSourceWait)
					value = client.AgentCIWatch(watch)
				case "review_queue":
					if args.reviewActiveQueue {
						value, err = runReviewActiveQueue(ctx, service, options)
					} else {
						value, err = service.ReviewQueue(ctx, options)
					}
				case "review_pull":
					value, err = service.ReviewPull(ctx, args.pullNumber, args.snapshot)
				case "review_attempts":
					value, err = service.ReviewAttempts(ctx, args.pullNumber, client.ReviewAttemptOptions{PageOptions: options, Snapshot: args.snapshot})
				case "review_runs":
					var runs client.ReviewRuns
					runs, err = service.ReviewRuns(ctx, args.pullNumber, client.ReviewRunOptions{PageOptions: options, Snapshot: args.snapshot})
					value = client.AgentReviewRuns(runs)
				case "review_run":
					value, err = service.ReviewRun(ctx, args.id, args.snapshot)
				case "review_policy_assess":
					var assessment client.ReviewPolicyAssessment
					assessment, err = service.ReviewPolicyAssessment(ctx, args.id)
					value = client.AgentReviewPolicy(assessment)
				case "review_evidence_read":
					var evidence client.ReviewEvidence
					evidence, err = service.ReviewEvidence(ctx, args.id)
					value = evidence
					if err == nil && args.evidenceView.Active() {
						value = client.ViewReviewEvidence(evidence, args.evidenceView)
					}
				case "review_adjudication_read":
					value, err = service.ReviewAdjudication(ctx, args.id)
				case "review_finding_route":
					value, err = service.CreateReviewFindingRoute(ctx, args.key, args.id, args.reviewRoute)
				case "review_route_read":
					value, err = service.ReviewFindingRoute(ctx, args.id)
				case "review_routes_list":
					value, err = service.ReviewFindingRoutes(ctx, args.pullNumber, options)
				case "review_route_create":
					value, err = service.CreateReviewRouteEntry(ctx, args.key, args.reviewRouteEntry)
				case "review_route_decide":
					value, err = service.DecideReviewFindingRoute(ctx, args.key, args.id, args.reviewRouteDecision)
				case "review_route_fix":
					value, err = service.FixReviewFindingRoute(ctx, args.key, args.id, args.reviewRouteFix)
				case "review_findings_decide":
					value, err = service.DecideReviewFindings(ctx, args.key, args.id, args.reviewDecisionBatch)
				case "review_findings_fix":
					value, err = service.RecordReviewFixes(ctx, args.key, args.id, args.reviewFixBatch)
				case "review_finding_decide":
					value, err = service.DecideReviewFinding(ctx, args.key, args.id, args.reviewDecision)
				case "review_finding_operational_fix":
					value, err = service.RecordReviewOperationalFix(ctx, args.key, args.id, args.reviewOperationalFix)
				case "review_finding_fix":
					value, err = service.RecordReviewFix(ctx, args.key, args.id, args.reviewFix)
				case "review_finding_correct_fix":
					value, err = service.CorrectReviewFindingFix(ctx, args.key, args.id, args.reviewFixCorrection)
				case "review_source_finalize":
					value, err = service.FinalizeReviewSource(ctx, args.key, args.id, args.reviewFinalize)
				case "worker_pause_read":
					value, err = service.WorkerPause(ctx, args.worker)
				case "worker_pause_replace":
					value, err = service.ReplaceWorkerPause(ctx, args.key, args.pause, args.worker)
				case "worker_pause_history":
					value, err = service.WorkerPauseHistory(ctx, options, args.worker)
				case "worker_wake_location_read":
					value, err = service.WorkerReach(ctx, args.worker)
				case "worker_wake_location_claim":
					value, err = service.ClaimWakeLocation(ctx, args.key, args.wakeLocation, args.worker)
				case "worker_role_read":
					value, err = service.RoleBrief(ctx, args.worker)
				case "worker_role_replace":
					value, err = service.ReplaceRoleBrief(ctx, args.key, args.roleBrief, args.worker)
				case "people_list":
					value, err = service.People(ctx)
				case "project_roles_list":
					value, err = service.ProjectRoles(ctx)
				case "project_role_set":
					value, err = service.SetProjectRole(ctx, args.key, args.role, args.roleSet)
				case "project_role_history":
					value, err = service.ProjectRoleHistory(ctx, args.role, options)
				case "workers_list":
					value, err = service.WorkersView(ctx, options, args.includeRetired, args.workerView)
				case "jobs_list":
					value, err = service.Jobs(ctx, options, client.JobFilter{WorkerID: args.worker, Status: args.status})
				case "jobs_assigned":
					value, err = service.Jobs(ctx, options, client.JobFilter{WorkerID: binding.Context.WorkerID, Status: args.status})
				case "job_primary_read":
					value, err = service.PrimaryJob(ctx, args.worker)
				case "job_primary_history":
					value, err = service.PrimaryJobHistory(ctx, options, args.worker)
				case "job_primary_replace":
					value, err = service.ReplacePrimaryJob(ctx, args.key, args.primary, args.worker)
				case "job_summary_read":
					value, err = service.JobSummary(ctx, args.id)
				case "job_summary_set":
					value, err = service.SetJobSummary(ctx, args.key, args.id, args.summary)
				case "job_status_read":
					value, err = runJobStatus(ctx, service, args)
				case "setting_list":
					value, err = service.Settings(ctx)
				case "setting_read":
					value, err = forProject(service, args.settingProject, func(c *client.Client) (any, error) { return c.Setting(ctx, args.id) })
				case "setting_history":
					value, err = service.SettingHistory(ctx, args.id, args.setting.Scope, client.PageOptions{Limit: args.limit, Cursor: args.cursor})
				case "setting_reset":
					value, err = forProject(service, args.settingProject, func(c *client.Client) (any, error) {
						return c.ResetSetting(ctx, args.key, args.id, settingsmodel.ResetRequest{Scope: args.setting.Scope, ExpectedRevision: args.setting.ExpectedRevision})
					})
				case "setting_set":
					value, err = forProject(service, args.settingProject, func(c *client.Client) (any, error) { return c.SetSetting(ctx, args.key, args.id, args.setting) })
				case "job_read":
					value, err = service.Job(ctx, args.id)
				case "job_revision_read":
					value, err = service.JobRevision(ctx, args.id, args.jobRevision)
				case "job_history":
					value, err = service.JobHistory(ctx, args.id, options)
				case "job_update":
					value, err = service.UpdateJob(ctx, args.key, args.id, args.patch)
				case "job_log_read":
					value, err = service.JobLog(ctx, args.id, options)
				case "job_progress_history":
					value, err = service.JobProgressHistory(ctx, args.id, options)
				case "job_checklist_read":
					value, err = service.JobChecklist(ctx, args.id)
				case "job_checklist_replace":
					value, err = service.ReplaceJobChecklist(ctx, args.key, args.id, args.checklist)
				case "job_checklist_item_update":
					value, err = service.UpdateJobChecklistItem(ctx, args.key, args.id, args.itemID, args.checklistItem)
				case jobQuestionAskTool:
					value, err = service.AskJobQuestion(ctx, args.key, args.id, args.ask)
				case jobFileAddTool:
					value, err = service.AddJobFile(ctx, args.key, args.id, args.file)
				case jobFileRemoveTool:
					value, err = service.RemoveJobFile(ctx, args.key, args.id, args.itemID)
				case jobFileReadTool:
					var contents jobFileContents
					contents.file, contents.data, err = service.JobFile(ctx, args.id, args.itemID)
					value = contents
				case jobQuestionUpdateTool:
					value, err = service.UpdateJobQuestion(ctx, args.key, args.id, args.itemID, args.question)
				case "job_checklist_history":
					value, err = service.JobChecklistHistory(ctx, args.id, options)
				case "outbox_list":
					value, err = service.Outbox(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Newest: args.newest}, args.worker)
				case "inbox_delivery_read":
					value, err = service.MessageDelivery(ctx, args.id)
				case "inbox_list":
					value, err = service.InboxList(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Newest: args.newest, Attention: true}, args.worker)
				case "inbox_snapshot":
					value, err = service.InboxSnapshot(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Newest: args.newest})
				case "inbox_events":
					value, err = service.MessageEvents(ctx, args.cursor, args.limit, args.waitMS)
				case "inbox_thread":
					value, err = service.Conversation(ctx, args.id, options)
				case "inbox_message_read":
					value, err = service.Message(ctx, args.id)
				case "jobs_create":
					value, err = service.CreateJob(ctx, args.key, args.create)
				case "inbox_send":
					value, err = service.SendMessage(ctx, args.key, args.send)
				case "inbox_seen_batch", "inbox_ack_batch":
					value, err = service.MarkMessages(ctx, args.key, tool.name == "inbox_ack_batch", args.messageIDs, args.id)
				case "inbox_seen":
					value, err = service.MarkSeen(ctx, args.key, args.id)
				case "inbox_ack":
					if args.closeReason != "" {
						value, err = service.CloseQuestion(ctx, args.key, args.id, args.closeReason)
					} else {
						value, err = service.Acknowledge(ctx, args.key, args.id)
					}
				}
			}
			if connector != nil {
				// Native transactions and waits enforce current authority. Recheck
				// before returning, including results already read by the client.
				recheck := reauthorizeConnector(connector.lifetime, remote.store, connector.token, connector.binding)
				if recheck != nil {
					var failure error = connectorRecheckFailure(recheck, write)
					if multiProject {
						failure = connectorProjectReplayError(failure)
					}
					return resultFailure(failure), nil
				}
			}
			if err != nil {
				if multiProject {
					err = connectorProjectReplayError(err)
				}
				return resultFailure(err), nil
			}
			if picture, ok := value.(pagepicturemodel.Picture); ok {
				return pagePictureResult(picture), nil
			}
			if contents, ok := value.(jobFileContents); ok {
				return jobFileResult(contents), nil
			}
			return result(value, false), nil
		}
		handlers[tool.name] = handler
		s.AddTool(&mcp.Tool{Name: tool.name, Description: tool.description, InputSchema: tool.schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: policy.ReadOnly, IdempotentHint: true, DestructiveHint: &destructive, OpenWorldHint: &openWorld}}, withProgressKeepalive(handler, progressKeepaliveInterval))
	}
	addBatchTool(s, handlers, known)
	// Keep unknown tool errors concise rather than reflecting untrusted names.
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if call, ok := request.(*mcp.CallToolRequest); ok && !known[call.Params.Name] {
					if feature, gone := removed.Tool(call.Params.Name); gone {
						return resultFailure(removedTool(feature)), nil
					}
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "The requested tool is unavailable."}
				}
			}
			response, err := next(ctx, method, request)
			if method == "tools/list" && err == nil && remote != nil && remote.store != nil {
				hidePagePictures(ctx, remote.store, response)
			}
			return response, err
		}
	})
	return s
}

func removedTool(feature removed.Feature) *Diagnostic {
	return diagnostic(removed.Code, feature.Message(), feature.Action())
}

func result(value any, isError bool) *mcp.CallToolResult {
	data, err := json.Marshal(value)
	if err != nil || len(data) > 4<<20 {
		return resultFailure(diagnostic("output_invalid", "The tool result could not be encoded within its bound.", "Use a smaller explicit page or check service compatibility."))
	}
	return &mcp.CallToolResult{StructuredContent: value, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}, IsError: isError}
}
func resultFailure(err error) *mcp.CallToolResult {
	d := diagnostic("service_unavailable", "The scoped operation could not be completed.", "Check the configured service and current access.")
	var failure *client.Error
	var local *Diagnostic
	if errors.As(err, &failure) {
		d = &Diagnostic{Code: failure.Code, Message: failure.Message, Action: failure.Action, Details: failure.Details, RequestID: failure.RequestID, OutcomeUnknown: failure.OutcomeUnknown}
	} else if errors.As(err, &local) {
		d = local
	}
	return result(struct {
		Error *Diagnostic `json:"error"`
	}{d}, true)
}

// Pictures retain their prior eight-call remote ceiling without consuming
// the ordinary long-wait slots. The shared request and daemon caps still apply.
func (remote *remoteMCP) waitPool(name string, timeout time.Duration, explicitWait bool) chan struct{} {
	if name == pagePictureTool {
		return remote.pagePictureSlots
	}
	if actionsReadTool(name) {
		return remote.actionsReads
	}
	if name == "wait_for_messages" || timeout > 15*time.Second || explicitWait {
		return remote.waits
	}
	return nil
}

// The SDK may detach the tool context from the HTTP request. Reserve
// time on the original clock for reauthorization and the response.
func toolCallContext(ctx context.Context, connector *connectorRequest, timeout time.Duration) (context.Context, context.CancelFunc) {
	if connector != nil {
		if end, ok := connector.lifetime.Deadline(); ok {
			timeout = min(timeout, time.Until(end)-remoteAuthBudget-remoteWriteBudget)
		}
	}
	return context.WithTimeout(ctx, timeout)
}

// Identity bootstrap may use ten seconds before the selected quiet wait; the
// client wait budget supplies five further seconds for response transport.
func toolWaitBudgets(name string, args arguments) (dispatch, admission time.Duration) {
	timeout := 5 * time.Second
	switch name {
	case "actions_liveness_read", "actions_job_log_read":
		timeout = client.ActionsDiagnosticBudget
	case jobFileAddTool:
		timeout = client.JobFileUploadBudget
	case jobFileReadTool:
		timeout = 15 * time.Second
	case "actions_run_read":
		timeout = client.ActionsRunBudget(args.actionsRunDiagnostic.WaitSeconds)
	case pagePictureTool:
		timeout = pagepicturemodel.RequestBudget
	case "wait_for_messages":
		timeout = client.MessageWaitBudget(args.messageWaitSeconds)
	case "review_source_refresh", "review_checkpoint_publish", "review_checkpoint_recover":
		timeout = client.SourceRefreshBudget(args.reviewSourceWait)
	case "review_start", "review_selection_read", "review_request", "review_operation_read", "wait_for_ci", "wait_for_reviews":
		timeout = client.ReviewOperationBudget(args.reviewSourceWait)
	}
	return max(timeout+10*time.Second, 15*time.Second), max(timeout, 15*time.Second)
}

func toolCallBudget(name string, args arguments) time.Duration {
	dispatch, _ := toolWaitBudgets(name, args)
	return dispatch
}

func actionsReadTool(name string) bool {
	return name == "actions_liveness_read" || name == "actions_run_read" || name == "actions_job_log_read"
}

func remoteWaitOverloaded(tool string) *Diagnostic {
	action := "Retry the selected call later with its original arguments and key."
	if actionsReadTool(tool) {
		action = "Retry the selected read later with the same arguments."
	}
	return diagnostic("overloaded", "Remote tool wait capacity is occupied.", action)
}

// Actions wait values are normalized exactly and capped only after strict validation.
func capParsedToolWait(name string, args arguments) (arguments, int) {
	if name == "actions_run_read" && args.actionsRunDiagnostic.WaitSeconds > mcpActionsWaitCeilingSeconds {
		requested := args.actionsRunDiagnostic.WaitSeconds
		args.actionsRunDiagnostic.WaitSeconds = mcpActionsWaitCeilingSeconds
		return args, requested
	}
	return args, 0
}
