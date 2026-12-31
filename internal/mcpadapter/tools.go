package mcpadapter

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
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
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func actionsReadTool(name string) bool {
	return name == "actions_liveness_read" || name == "actions_run_read" || name == "actions_job_log_read"
}

const maxToolWaitSeconds = 900

type arguments struct {
	projectStatus              *projectStatusCall
	externalHostedSettlement   client.ExternalHostedSettlementRequest
	subagentRecord             client.SubagentRecordRequest
	subagentUpdate             client.SubagentUpdateRequest
	decisionBefore             int64
	following                  client.ConfigureReviewFollowingRequest
	queuePriority              client.ReviewQueuePriorityChange
	reviewDecisionBatch        client.ReviewDecisionBatchRequest
	reviewFixBatch             client.ReviewFixBatchRequest
	reviewPullScheduling       client.ConfigureReviewPullSchedulingRequest
	reviewWatch                client.ReviewWatchOptions
	workStyle                  workStyleArguments
	setting                    settingsmodel.SetRequest
	settingProject             string
	ask                        client.AskJobQuestionRequest
	file                       client.AddJobFileRequest
	question                   client.UpdateJobQuestionRequest
	itemID                     string
	pagePicture                pagepicturemodel.Request
	roleBrief                  client.ReplaceRoleBriefRequest
	projectRole                client.SetProjectRoleRequest
	search                     client.SearchOptions
	changesDays                int
	actionsDiagnostic          client.ActionsDiagnosticOptions
	actionsRunDiagnostic       client.ActionsRunDiagnosticOptions
	reviewDeferred             client.ReviewDeferredOptions
	reviewActivity             client.ReviewActivityOptions
	auditChannel               string
	auditBefore                int64
	auditLimit                 int
	actionsJobLog              client.ActionsJobLogOptions
	operationControl           client.ReviewOperationControl
	ciWatchTargets             []client.CIWatchTarget
	ownerManagement            *ownerManagementInvocation
	existingManagement         *existingManagementArgs
	includeRetired             bool
	includeBlockers            bool
	jobRevision                int64
	reviewRun                  client.ReviewRunRequest
	reviewOperations           client.ReviewOperationsOptions
	operationStatus            *operationStatusInput
	adoption                   *adoptionArgs
	roundChannel               string
	roundControl               client.ConfigureReviewRoundControlRequest
	queueEdit                  json.RawMessage
	queueChange                client.ReviewQueueChange
	reviewCIDiagnostics        bool
	notes                      *noteToolCall
	health                     *healthToolCall
	projectMap                 *projectMapToolCall
	reviewCheckpoint           client.ReviewCheckpointRequest
	reviewCheckpointRecovery   client.ReviewCheckpointRecovery
	limit                      int
	waitMS                     int
	messageWaitSeconds         int
	cursor, worker, status, id string
	unread, unack, attention   bool
	newest                     bool
	assignments                bool
	assignmentAfter            string
	snapshot                   string
	pullNumber                 int64
	key                        string
	create                     client.CreateJobRequest
	send                       client.SendMessageRequest
	patch                      client.UpdateJobRequest
	checklist                  client.ReplaceChecklistRequest
	checklistItem              client.UpdateChecklistItemRequest
	summary                    client.SetJobSummaryRequest
	primary                    client.ReplacePrimaryJobRequest
	pause                      client.ReplaceWorkerPauseRequest
	wakeLocation               client.WakeLocationClaim
	fleetWakeReport            client.FleetWakeReportOptions
	reviewRoute                client.ReviewRouteRequest
	reviewRouteDecision        client.ReviewRouteDecisionRequest
	reviewRouteFix             client.ReviewRouteFixRequest
	reviewDecision             client.ReviewDecisionRequest
	reviewFix                  client.ReviewFixRequest
	reviewFinalize             client.ReviewFinalizeRequest
	reviewRequest              client.ReviewRequest
	reviewSource               client.ReviewSourceRequest
	reviewSourceWait           int
}
type definition struct {
	name, description string
	schema            map[string]any
}

func boundServer(binding profile.Binding) *mcp.Server {
	return connectorToolServer(binding, nil, false, false)
}

func connectorToolServer(stdioBinding profile.Binding, remote *remoteMCP, multiProject, multiWorker bool) *mcp.Server {
	options := &mcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}, PageSize: 160}
	if remote != nil {
		options.SupportedProtocolVersions = remoteProtocolVersions
		options.PageSize = 64
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "firecontroller", Version: Version}, options)
	definitions := append(toolDefinitions(), checkpointDefinitions()...)
	definitions = append(definitions, ownerManagementDefinitions()...)
	definitions = append(definitions, existingManagementDefinitions()...)
	definitions = append(definitions, reviewRunDefinitions()...)
	definitions = append(definitions, operationListDefinition(), operationControlDefinition())
	definitions = append(definitions, roundControlDefinitions()...)
	definitions = append(definitions, adoptionDefinitions()...)
	definitions = append(definitions, queueEditDefinition())
	definitions = append(definitions, queueChangeDefinitions()...)
	definitions = append(definitions, jobProgressDefinitions()...)
	definitions = append(definitions, jobSummaryDefinitions()...)
	definitions = append(definitions, jobStatusDefinitions()...)
	definitions = append(definitions, jobRevisionDefinition())
	definitions = append(definitions, searchDefinition(), jobChangesDefinition(), pagePictureDefinition())
	definitions = append(definitions, primaryJobDefinitions()...)
	definitions = append(definitions, workerPauseDefinitions()...)
	definitions = append(definitions, projectRoleDefinitions()...)
	definitions = append(definitions, wakeLocationDefinitions()...)
	definitions = append(definitions, fleetWakeReportDefinition())
	definitions = append(definitions, noteDefinitions()...)
	definitions = append(definitions, healthDefinitions()...)
	definitions = append(definitions, projectMapDefinitions()...)
	definitions = append(definitions, messageWaitDefinition())
	definitions = append(definitions, reviewLaneAuditDefinitions()...)
	definitions = append(definitions, ciWatchDefinition(), actionsDiagnosticDefinition(), actionsRunDiagnosticDefinition(), actionsJobLogDefinition(), reviewDeferredDefinition(), reviewActivityDefinition())
	if remote != nil {
		definitions = append(definitions, connectorProjectsDefinition())
	}
	known := make(map[string]bool)
	transports := sessionTransports{pools: make(map[*mcp.ServerSession]*client.TransportPool)}
	for _, tool := range definitions {
		known[tool.name] = true
		queueChange := queueChangeTool(tool.name)
		write := healthWrite(tool.name) || queueChange || ownerManagementWrite(tool.name) || existingManagementWrite(tool.name) || tool.name == "review_operation_control" || adoptionWrite(tool.name) || tool.name == "review_rounds_configure" || tool.name == "review_queue_edit" || projectMapWrite(tool.name) || noteWrite(tool.name) || tool.name == "worker_pause_replace" || tool.name == "worker_role_replace" || tool.name == "project_role_set" || wakeLocationWrite(tool.name) || checkpointWrite(tool.name) || mutationTool(tool.name) || tool.name == "review_request" || tool.name == "review_source_refresh"
		remoteWrite := remote != nil && write
		selectActor := tool.name != connectorProjectsTool && (multiWorker || remoteWrite)
		if selectActor {
			tool = actingWorkerDefinition(tool, remoteWrite)
		}
		if tool.name != connectorProjectsTool && multiProject {
			tool = multiProjectDefinition(tool)
		}
		openWorld := tool.name == "project_repository_set" || actionsReadTool(tool.name) || existingManagementExternal(tool.name) || tool.name == "health_test_push" || tool.name == "wait_for_ci" || tool.name == "review_start" || checkpointWrite(tool.name) || tool.name == "review_request" || tool.name == "review_source_refresh"
		destructive := wakeLocationWrite(tool.name) || tool.name == "health_settings_replace" || tool.name == "review_queue_remove" || ownerManagementDestructive(tool.name) || existingManagementDestructive(tool.name) || tool.name == "review_operation_control" || adoptionDestructive(tool.name) || tool.name == "review_rounds_configure" || tool.name == "review_queue_edit" || tool.name == "worker_pause_replace" || tool.name == "worker_role_replace" || tool.name == "project_role_set" || tool.name == "job_primary_replace" || tool.name == "map_entry_replace" || tool.name == "map_entry_update" || tool.name == "job_workstream_replace" || tool.name == "note_update" || tool.name == "job_update" || tool.name == "job_checklist_replace" || tool.name == "job_summary_set" || tool.name == "job_checklist_item_update" || tool.name == "review_finding_decide" || tool.name == "review_finding_fix" || tool.name == "review_finding_route" || tool.name == "review_route_decide" || tool.name == "review_route_fix"
		handler := func(ctx context.Context, request *mcp.CallToolRequest) (response *mcp.CallToolResult, protocolErr error) {
			var args arguments
			var err error
			writeMayHaveReached := false
			writeFailure := func(err error) *mcp.CallToolResult {
				if remoteWrite && multiProject {
					err = connectorProjectReplayError(err)
				}
				return resultFailure(err)
			}
			finishNative := func(value any, err error) *mcp.CallToolResult {
				if remoteWrite {
					writeMayHaveReached = nativeWriteMayHaveReached(err)
				}
				if err != nil {
					return writeFailure(err)
				}
				return result(value, false)
			}
			raw := request.Params.Arguments
			var project, actingWorker string
			if tool.name != connectorProjectsTool && multiProject {
				raw, project, err = selectedConnectorProjectArguments(raw)
				if err != nil {
					return resultFailure(err), nil
				}
			}
			if selectActor {
				raw, actingWorker, err = selectedConnectorArgument(raw, "as_worker", remoteWrite)
				if err != nil {
					return resultFailure(err), nil
				}
			}
			binding := stdioBinding
			var connector *connectorRequest
			var heldActionsSlot chan struct{}
			if remote != nil {
				connector, _ = ctx.Value(connectorRequestKey{}).(*connectorRequest)
				if connector == nil {
					return resultFailure(connectorAccessChanged(false)), nil
				}
				if tool.name == connectorProjectsTool {
					projectID, cursor, err := connectorProjectPageArguments(raw)
					if err != nil {
						return resultFailure(err), nil
					}
					var value connectorProjects
					if cursor == "" {
						value, err = connectorProjectCatalog(ctx, remote.store, connector)
					} else {
						value, err = connectorProjectCatalogContinuation(ctx, remote.store, connector, projectID, cursor)
					}
					if err != nil {
						return resultFailure(err), nil
					}
					return result(value, false), nil
				}
				if multiProject {
					connector, err = selectConnectorProject(ctx, remote.store, connector, project, actingWorker)
				} else {
					connector, err = selectCurrentConnectorWorker(ctx, remote.store, connector, actingWorker)
				}
				if err != nil {
					return resultFailure(err), nil
				}
				binding.Context = connector.identity
				// Register this first so it runs after the final authorization
				// defer, even if client bootstrap fails after acquisition.
				defer func() {
					if heldActionsSlot != nil {
						<-heldActionsSlot
					}
				}()
				// The bearer and worker must still be authorized once a tool
				// produces a response, including when the operation had to wait.
				after := ctx
				defer func() {
					if response == nil {
						return
					}
					if err := reauthorizeConnector(after, remote.store, connector.token, connector.binding); err != nil {
						response = writeFailure(connectorRecheckFailure(err, writeMayHaveReached))
					}
				}()
			}
			if tool.name == "wait_for_ci" {
				args, err = ciWatchArguments(raw)
			} else if ownerManagementTool(tool.name) {
				args, err = ownerManagementArguments(tool.name, raw)
			} else if existingManagementTool(tool.name) {
				args.existingManagement, err = parseExistingManagementArguments(tool.name, raw)
			} else if adoptionTool(tool.name) {
				args.adoption, err = parseAdoptionArguments(tool.name, raw)
			} else if tool.name == "review_rounds_read" || tool.name == "review_rounds_configure" {
				args, err = roundControlArguments(tool.name, raw)
			} else if projectMapTool(tool.name) {
				args, err = projectMapArguments(tool.name, raw)
			} else if tool.name == "wait_for_messages" {
				args, err = messageWaitArguments(raw)
			} else if noteTool(tool.name) {
				args, err = noteArguments(tool.name, raw)
			} else if healthTool(tool.name) {
				args, err = healthArguments(tool.name, raw)
			} else if projectRoleTool(tool.name) {
				args, err = projectRoleArguments(tool.name, raw)
			} else if workerPauseTool(tool.name) {
				args, err = workerPauseArguments(tool.name, raw)
			} else if wakeLocationTool(tool.name) {
				args, err = wakeLocationArguments(tool.name, raw)
			} else {
				args, err = parseArguments(tool.name, raw)
			}
			if err != nil {
				if queueChange || reviewControlTool(tool.name) || reviewSchedulingTool(tool.name) || noteTool(tool.name) || tool.name == "wait_for_messages" {
					err = explainInvalidArguments(err, tool.schema, raw)
				}
				return resultFailure(err), nil
			}
			var cappedWait int
			args, cappedWait = capParsedToolWait(tool.name, args)
			defer func() { response = noteToolWaitCap(tool.name, response, cappedWait) }()
			if tool.name == "context" {
				return result(struct {
					profile.Context
					buildinfo.Connection
				}{binding.Context, buildinfo.ConnectionInfo(Version)}, false), nil
			}
			timeout, admissionBudget := toolWaitBudgets(tool.name, args)
			// Identity recovery gets up to ten seconds; operations keep their own limits.
			ctx, cancel, _ := toolDispatchContext(ctx, connector, tool.name, timeout)
			defer cancel()
			var service *client.Client
			if connector == nil {
				service, err = transports.newClient(ctx, binding, request.Session)
			} else {
				stop := context.AfterFunc(connector.lifetime, cancel)
				defer stop()
				if slots := remote.waitPool(tool.name, admissionBudget, args.waitMS > 0); slots != nil {
					select {
					case slots <- struct{}{}:
						if actionsReadTool(tool.name) {
							heldActionsSlot = slots
						} else {
							defer func() { <-slots }()
						}
					default:
						return resultFailure(remoteWaitOverloaded(tool.name)), nil
					}
				}
				service, err = client.NewConnector(ctx, connector.identity, remote.destination, connector.token, connector.access.ExpectedIdentity(), remote.pool)
			}
			if err != nil {
				return resultFailure(err), nil
			}
			defer service.Close()
			args = fitReviewWait(ctx, tool.name, args)
			options := client.PageOptions{Limit: args.limit, Cursor: args.cursor}
			var value any
			if ownerManagementTool(tool.name) {
				value, err = executeOwnerManagement(ctx, service, args.ownerManagement)
				return finishNative(value, err), nil
			}
			if existingManagementTool(tool.name) {
				value, err = executeExistingManagement(ctx, service, args.existingManagement)
				return finishNative(value, err), nil
			}
			switch tool.name {
			case pagePictureTool:
				picture, err := service.PagePicture(ctx, args.pagePicture)
				if err != nil {
					return resultFailure(err), nil
				}
				return pagePictureResult(picture), nil
			case "health_issues_list", "health_issue_read", "health_issue_resolve", "health_settings_read", "health_settings_replace", "health_test_push", "health_issue_report":
				value, err = executeHealthTool(ctx, service, args.health)
			case "review_start":
				var result client.ReviewRunResult
				result, err = service.RunReview(ctx, args.key, args.reviewRun, args.reviewSourceWait)
				value = client.AgentReviewRunResult(result)
			case "review_selection_read":
				var result client.ReviewRunState
				result, err = service.WaitReviewSelection(ctx, args.id, args.reviewSourceWait)
				value = client.AgentReviewSelection(result)
			case "review_round_adoption_preview", "review_round_adoption_apply", "review_obligations_list", "review_obligation_read", "review_obligations_import_preview", "review_obligations_import_apply", "review_obligation_retarget", "review_obligation_resolve":
				value, err = executeAdoption(ctx, service, args.adoption)
			case "review_rounds_read":
				var control client.ReviewRoundControl
				control, err = service.ReviewRoundControl(ctx, args.pullNumber, args.roundChannel)
				value = client.AgentReviewRounds(control)
			case "review_rounds_configure":
				value, err = service.ConfigureReviewRoundControl(ctx, args.pullNumber, args.roundChannel, args.key, args.roundControl)
			case "review_queue_edit":
				value, err = service.EditReviewQueue(ctx, args.key, args.queueEdit)
			case "review_queue_add", "review_queue_move", "review_queue_remove", "review_queue_restore", "review_queue_reorder":
				value, err = service.ChangeReviewQueue(ctx, strings.TrimPrefix(tool.name, "review_queue_"), args.key, args.queueChange)
			case "map_entry_create", "map_entry_replace", "map_entry_update", "map_entry_list", "map_editorial_read", "map_entry_read", "map_entry_history", "map_entry_revision_read", "job_workstream_read", "job_workstream_replace", "job_workstream_history":
				value, err = executeProjectMapTool(ctx, service, args.projectMap)
			case "wait_for_messages":
				if args.assignments {
					value, err = service.WaitForMessagesWithAssignments(ctx, args.cursor, args.limit, args.messageWaitSeconds)
				} else {
					value, err = service.WaitForMessages(ctx, args.cursor, args.limit, args.messageWaitSeconds)
				}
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
			case "review_execution_read":
				value, err = service.ReviewExecution(ctx)
			case "review_operations_list":
				value, err = service.ReviewOperations(ctx, args.reviewOperations)
			case "actions_liveness_read":
				value, err = service.ActionsLiveness(ctx, args.actionsDiagnostic)
			case "actions_run_read":
				value, err = service.ActionsRun(ctx, args.actionsRunDiagnostic)
			case "review_lane_diagnostic":
				value, err = service.ReviewLaneDiagnostic(ctx, args.auditChannel)
			case "review_selection_decision_history":
				value, err = service.ReviewSelectionDecisionHistory(ctx, args.auditChannel, args.auditBefore, args.auditLimit)
			case "review_activity_read":
				value, err = service.ReviewActivity(ctx, args.reviewActivity)
			case "review_deferred_list":
				value, err = service.ReviewDeferred(ctx, args.reviewDeferred)
			case "actions_job_log_read":
				value, err = service.ActionsJobLog(ctx, args.actionsJobLog)
			case "wait_for_ci":
				var watch client.CIWatchResult
				watch, err = service.WatchCIWithFailedJobs(ctx, args.ciWatchTargets, args.reviewSourceWait)
				value = client.AgentCIWatch(watch)
			case "review_operation_control":
				value, err = service.ControlReviewOperation(ctx, args.key, args.id, args.operationControl)
			case "review_operation_read":
				value, err = executeOperationStatus(ctx, service, args.operationStatus)
			case "review_request":
				result, requestErr := service.RequestReview(ctx, args.key, args.reviewRequest, args.reviewSourceWait)
				value, err = client.AgentReviewRequestResult(result), requestErr
			case "review_checkpoint_publish":
				value, err = service.RequestReviewCheckpoint(ctx, args.key, args.reviewCheckpoint, args.reviewSourceWait)
			case "review_checkpoint_read":
				value, err = service.ReviewCheckpointPublication(ctx, args.id)
			case "review_checkpoint_recover":
				value, err = service.RecoverReviewCheckpoint(ctx, args.key, args.id, args.reviewCheckpointRecovery, args.reviewSourceWait)
			case "review_source_refresh":
				assessment, readErr := service.RefreshReviewSource(ctx, args.key, args.reviewSource, args.reviewSourceWait)
				value, err = client.AgentReviewSourceResult(assessment), readErr
			case "review_source_refresh_read":
				assessment, readErr := service.ReviewSourceOperation(ctx, args.id)
				value, err = client.AgentReviewSourceOperation(assessment), readErr
			case "review_source_policy_assess":
				assessment, readErr := service.ReviewSourcePolicyAssessment(ctx, args.pullNumber)
				value, err = client.AgentReviewSourcePolicy(assessment), readErr
			case "review_source_readiness":
				assessment, readErr := service.ReviewSourceReadiness(ctx, args.pullNumber)
				value, err = client.AgentReviewReadiness(assessment), readErr
			case "review_source_ci_assess":
				if args.reviewCIDiagnostics {
					assessment, readErr := service.ReviewSourceCIDiagnostics(ctx, args.pullNumber)
					value, err = client.AgentReviewCI(assessment), readErr
				} else {
					assessment, readErr := service.ReviewSourceCIAssessment(ctx, args.pullNumber)
					value, err = client.AgentReviewCI(assessment), readErr
				}
			case "review_queue":
				value, err = service.ReviewQueue(ctx, options)
			case "review_pull":
				value, err = service.ReviewPull(ctx, args.pullNumber, args.snapshot)
			case "review_attempts":
				value, err = service.ReviewAttempts(ctx, args.pullNumber, client.ReviewAttemptOptions{PageOptions: options, Snapshot: args.snapshot})
			case "review_runs":
				value, err = service.ReviewRuns(ctx, args.pullNumber, client.ReviewRunOptions{PageOptions: options, Snapshot: args.snapshot})
			case "review_run":
				value, err = service.ReviewRun(ctx, args.id, args.snapshot)
			case "review_policy_assess":
				assessment, readErr := service.ReviewPolicyAssessment(ctx, args.id)
				value, err = client.AgentReviewPolicy(assessment), readErr
			case "review_evidence_read":
				value, err = service.ReviewEvidence(ctx, args.id)
			case "review_adjudication_read":
				value, err = service.ReviewAdjudication(ctx, args.id)
			case "review_finding_route":
				value, err = service.CreateReviewFindingRoute(ctx, args.key, args.id, args.reviewRoute)
			case "review_route_read":
				value, err = service.ReviewFindingRoute(ctx, args.id)
			case "review_routes_list":
				value, err = service.ReviewFindingRoutes(ctx, args.pullNumber, options)
			case "review_route_decide":
				value, err = service.DecideReviewFindingRoute(ctx, args.key, args.id, args.reviewRouteDecision)
			case "review_route_fix":
				value, err = service.FixReviewFindingRoute(ctx, args.key, args.id, args.reviewRouteFix)
			case "review_finding_decide":
				value, err = service.DecideReviewFinding(ctx, args.key, args.id, args.reviewDecision)
			case "review_finding_fix":
				value, err = service.RecordReviewFix(ctx, args.key, args.id, args.reviewFix)
			case "review_source_finalize":
				value, err = service.FinalizeReviewSource(ctx, args.key, args.id, args.reviewFinalize)
			case "fleet_wake_report":
				value, err = service.FleetWakeReport(ctx, args.fleetWakeReport)
			case "worker_wake_location_read":
				value, err = service.OwnWakeLocation(ctx)
			case "worker_wake_location_claim":
				value, err = service.ClaimOwnWakeLocation(ctx, args.key, args.wakeLocation)
			case "worker_wake_location_clear":
				value, err = service.ClearOwnWakeLocation(ctx, args.key)
			case "worker_role_read":
				value, err = service.RoleBrief(ctx, args.worker)
			case "worker_role_replace":
				value, err = service.ReplaceRoleBrief(ctx, args.key, args.roleBrief, args.worker)
			case "project_roles_list":
				value, err = service.ProjectRoles(ctx)
			case "project_role_set":
				value, err = service.SetProjectRole(ctx, args.key, args.id, args.projectRole)
			case "project_role_history":
				value, err = service.ProjectRoleHistory(ctx, args.id, options)
			case "worker_pause_read":
				value, err = service.WorkerPause(ctx, args.worker)
			case "worker_pause_replace":
				value, err = service.ReplaceWorkerPause(ctx, args.key, args.pause, args.worker)
			case "worker_pause_history":
				value, err = service.WorkerPauseHistory(ctx, options, args.worker)
			case "workers_list":
				value, err = service.WorkersWithRetired(ctx, options, args.includeRetired)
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
			case "job_revision_read":
				value, err = service.JobRevision(ctx, args.id, args.jobRevision)
			case "job_status_read":
				value, err = runJobStatus(ctx, service, args)
			case "job_read":
				if args.includeBlockers {
					value, err = service.JobWithBlockers(ctx, args.id)
				} else {
					value, err = service.Job(ctx, args.id)
				}
			case "job_history":
				if args.jobRevision > 0 {
					value, err = service.JobRevision(ctx, args.id, args.jobRevision)
				} else {
					value, err = service.JobHistory(ctx, args.id, options)
				}
			case "project_search":
				value, err = service.Search(ctx, args.search)
			case "job_changes_list":
				value, err = service.JobChanges(ctx, args.changesDays)
			case "job_update":
				value, err = service.UpdateJob(ctx, args.key, args.id, args.patch)
			case "job_progress_history":
				value, err = service.JobProgressHistory(ctx, args.id, options)
			case "job_checklist_read":
				value, err = service.JobChecklist(ctx, args.id)
			case "job_checklist_replace":
				value, err = service.ReplaceJobChecklist(ctx, args.key, args.id, args.checklist)
			case "job_checklist_item_update":
				value, err = service.UpdateJobChecklistItem(ctx, args.key, args.id, args.itemID, args.checklistItem)
			case "job_checklist_history":
				value, err = service.JobChecklistHistory(ctx, args.id, options)
			case "inbox_message_read":
				value, err = service.Message(ctx, args.id)
			case "inbox_delivery_read":
				value, err = service.MessageDelivery(ctx, args.id)
			case "outbox_list":
				value, err = service.Outbox(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Newest: args.newest})
			case "inbox_list":
				value, err = service.Inbox(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Attention: args.attention, Newest: args.newest}, args.worker)
			case "inbox_snapshot":
				if args.assignmentAfter != "" {
					value, err = service.InboxSnapshotWithAssignmentRecovery(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Newest: args.newest}, args.assignmentAfter)
				} else {
					value, err = service.InboxSnapshot(ctx, options, client.InboxFilter{Unread: args.unread, Unacknowledged: args.unack, Newest: args.newest})
				}
			case "inbox_events":
				if args.assignments {
					value, err = service.MessageEventsWithAssignments(ctx, args.cursor, args.limit, args.waitMS)
				} else {
					value, err = service.MessageEvents(ctx, args.cursor, args.limit, args.waitMS)
				}
			case "inbox_thread":
				value, err = service.Conversation(ctx, args.id, options)
			case "jobs_create":
				value, err = service.CreateJob(ctx, args.key, args.create)
			case "inbox_send":
				value, err = service.SendMessage(ctx, args.key, args.send)
			case "inbox_seen":
				value, err = service.MarkSeen(ctx, args.key, args.id)
			case "inbox_ack":
				value, err = service.Acknowledge(ctx, args.key, args.id, args.worker)
			}
			return finishNative(value, err), nil
		}
		if rule, ok := permissions.MCP(tool.name); !ok || rule.ReadOnly == write {
			panic("mcpadapter: the permission table is missing or contradicts tool " + tool.name)
		}
		s.AddTool(&mcp.Tool{Name: tool.name, Description: tool.description, InputSchema: tool.schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: !write, IdempotentHint: tool.name != "health_test_push", DestructiveHint: &destructive, OpenWorldHint: &openWorld}}, withProgressKeepalive(handler, progressKeepaliveInterval))
	}
	// Keep unknown tool errors concise rather than reflecting untrusted names.
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if call, ok := request.(*mcp.CallToolRequest); ok && !known[call.Params.Name] {
					if feature, gone := removed.Tool(call.Params.Name); gone {
						return resultFailure(diagnostic(removed.Code, feature.Message(), feature.Action())), nil
					}
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "The requested tool is unavailable."}
				}
			}
			response, err := next(ctx, method, request)
			if method == "tools/list" && err == nil && remote != nil && remote.store != nil {
				hidePagePictures(remote.pagePictures, response)
			}
			return response, err
		}
	})
	return s
}

func result(value any, isError bool) *mcp.CallToolResult {
	data, err := json.Marshal(value)
	if err != nil || len(data) > 4<<20 {
		return resultFailure(diagnostic("output_invalid", "The tool result could not be encoded within its bound.", "Use a smaller explicit page or check service compatibility."))
	}
	return &mcp.CallToolResult{StructuredContent: value, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}, IsError: isError}
}

// The native client distinguishes known no-write results from an uncertain
// dispatch. An unclassified post-dispatch error is conservatively uncertain.
func nativeWriteMayHaveReached(err error) bool {
	var typed *client.Error
	if errors.As(err, &typed) {
		return typed.OutcomeUnknown
	}
	var local *Diagnostic
	if errors.As(err, &local) {
		return local.OutcomeUnknown
	}
	return true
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

// toolWaitBudgets separates the actual operation's admission budget from the
// outer dispatch allowance for identity recovery. Only the operation's wait
// may consume the connector-wide long-wait slots.
func toolWaitBudgets(name string, args arguments) (dispatch, admission time.Duration) {
	admission = 5 * time.Second
	setup := time.Duration(0)
	switch {
	case name == "actions_run_read":
		admission = client.ActionsRunBudget(args.actionsRunDiagnostic.WaitSeconds)
		setup = 10 * time.Second
	case name == pagePictureTool:
		admission = pagepicturemodel.RequestBudget
		setup = 10 * time.Second
	case name == "wait_for_ci" || name == "wait_for_reviews":
		admission = toolCallBudget(args)
	case name == "wait_for_messages":
		admission = client.MessageWaitBudget(args.messageWaitSeconds)
		setup = 10 * time.Second
	case name == "review_source_refresh" || checkpointWrite(name):
		admission = client.SourceRefreshBudget(args.reviewSourceWait)
		setup = 10 * time.Second
	case name == "review_start" || name == "review_selection_read" || name == "review_request" || name == "review_operation_read":
		admission = client.ReviewOperationBudget(args.reviewSourceWait)
		setup = 10 * time.Second
	}
	if args.existingManagement != nil {
		admission = existingManagementBudget(args.existingManagement)
		setup = 0
	}
	return admission + setup, max(admission, 15*time.Second)
}

// Actions reads have their own bounded admission from bootstrap through
// result. Their longer dispatch budget must not consume ordinary wait slots.
func (remote *remoteMCP) waitPool(name string, timeout time.Duration, explicitWait bool) chan struct{} {
	// Keep the former eight-call ceiling for pictures without occupying
	// ordinary long waits; shared request and daemon caps still apply.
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

func remoteWaitOverloaded(tool string) *Diagnostic {
	action := "Retry the selected call later with its original arguments and key."
	if actionsReadTool(tool) {
		action = "Retry the selected read later with the same arguments."
	}
	return diagnostic("overloaded", "Remote tool wait capacity is occupied.", action)
}
