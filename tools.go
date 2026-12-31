package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"

	conf "kretto-mcp/config"
	"kretto-mcp/internal/kretto"
	"kretto-mcp/internal/kretto/oapi"
	"kretto-mcp/internal/metrics"
	"kretto-mcp/internal/tracing"
	"kretto-mcp/log"
)

const (
	// methodCallTool is the MCP method of a tool call
	methodCallTool = "tools/call"

	toolGetExecution = "kretto_get_execution"
	toolListJobs     = "kretto_list_jobs"
	toolGetJob       = "kretto_get_job"
	toolListCronJobs = "kretto_list_cronjobs"
	toolCreateJob    = "kretto_create_job"
	toolDeleteJob    = "kretto_delete_job"
	toolSuspendJob   = "kretto_suspend_job"
	toolResumeJob    = "kretto_resume_job"
	toolRunCronJob   = "kretto_run_cronjob"
	toolListActions  = "kretto_list_actions"
	toolGetAction    = "kretto_get_action"
)

// toolSpec describes one MCP tool: the contour it belongs to, whether it writes, and how it is registered
type toolSpec struct {
	name     string
	contour  string
	write    bool
	register func(server *mcp.Server, client *kretto.Client, toolLog log.Logger)
}

// GetExecutionInput is the input of the kretto_get_execution tool.
// Field names come from json tags; descriptions for the agent come from jsonschema tag
type GetExecutionInput struct {
	ID string `json:"id" jsonschema:"kretto task id (the id the execution result is stored under)"`
}

// ListJobsInput is the input of the kretto_list_jobs tool. An empty value means "no filter";
// page and page_size are 1-based in the specification, so zero means "use the default"
type ListJobsInput struct {
	Action   string `json:"action,omitempty" jsonschema:"filter by Action name (the job_type label)"`
	State    string `json:"state,omitempty" jsonschema:"filter by job state"`
	ID       string `json:"id,omitempty" jsonschema:"filter by task id (the job_id label)"`
	Trigger  string `json:"trigger,omitempty" jsonschema:"filter by trigger: api, manual, schedule or redis"`
	Page     int    `json:"page,omitempty" jsonschema:"page number, 1-based (default 1)"`
	PageSize int    `json:"page_size,omitempty" jsonschema:"entries per page, 1..100 (default 20)"`
}

// GetJobInput is the input of the kretto_get_job tool.
// Field names come from json tags; descriptions for the agent come from jsonschema tag
type GetJobInput struct {
	ID string `json:"id" jsonschema:"kretto task id (the id the Job is named after)"`
}

// ListCronJobsInput is the input of the kretto_list_cronjobs tool. An empty value means "no filter";
// page and page_size are 1-based in the specification, so zero means "use the default"
type ListCronJobsInput struct {
	Action   string `json:"action,omitempty" jsonschema:"filter by Action name (the job_type label)"`
	State    string `json:"state,omitempty" jsonschema:"filter by CronJob state: Active or Suspended"`
	Page     int    `json:"page,omitempty" jsonschema:"page number, 1-based (default 1)"`
	PageSize int    `json:"page_size,omitempty" jsonschema:"entries per page, 1..100 (default 20)"`
}

// CreateJobInput is the input of the kretto_create_job tool. The id is chosen by the caller: kretto
// uses it as the Job name, so a retry with the same id and type is an idempotent duplicate. The
// source is set by kretto itself (api), so it is not part of the input
type CreateJobInput struct {
	ID      string `json:"id" jsonschema:"task id (DNS-1123 label, the Job is named after it, unique within the namespace); a retry with the same id is safe"`
	Type    string `json:"type" jsonschema:"Action name to run (the job_type label)"`
	UserID  string `json:"user_id,omitempty" jsonschema:"caliing system user id"`
	Payload any    `json:"payload,omitempty" jsonschema:"task payload passed to the job as JSON (any JSON value)"`
	Meta    any    `json:"meta,omitempty" jsonschema:"task metadata as JSON (any JSON value)"`
}

// JobActionInput is the input of the job control tools (kretto_delete_job, kretto_suspend_job,
// kretto_resume_job): the task id identifies the Job created for it
type JobActionInput struct {
	ID string `json:"id" jsonschema:"kretto task id (the Job created for it)"`
}

// JobActionResponse is the output of the job control tools
type JobActionResponse struct {
	ID      string `json:"id" jsonschema:"kretto task id the job control call was made for"`
	Message string `json:"message" jsonschema:"message kretto answered the job control call with"`
}

// RunCronJobInput is the input of the kretto_run_cronjob tool
type RunCronJobInput struct {
	Name string `json:"name" jsonschema:"CronJob name (the k8s object name, not a task id)"`
}

// ListActionsInput is the input of the kretto_list_actions tool. An omitted enabled filter lists
// every Action; page and page_size are 1-based in the specification, so zero means "use the default"
type ListActionsInput struct {
	Name     string `json:"name,omitempty" jsonschema:"exact Action name filter, omit to list all Actions"`
	Enabled  *bool  `json:"enabled,omitempty" jsonschema:"filter by the enabled flag; omit to list all Actions"`
	Page     int    `json:"page,omitempty" jsonschema:"page number, 1-based (default 1)"`
	PageSize int    `json:"page_size,omitempty" jsonschema:"entries per page, 1..100 (default 20)"`
}

// GetActionInput is the input of the kretto_get_action tool
type GetActionInput struct {
	Name string `json:"name" jsonschema:"Action name (the k8s object name)"`
}

// toolSpecs lists every tool of the server in registration order
func toolSpecs() []toolSpec {
	return []toolSpec{
		{toolGetExecution, conf.ContourExecutions, false, addGetExecutionTool},
		{toolListJobs, conf.ContourJobs, false, addListJobsTool},
		{toolGetJob, conf.ContourJobs, false, addGetJobTool},
		{toolListCronJobs, conf.ContourCronJobs, false, addListCronJobsTool},
		{toolListActions, conf.ContourActions, false, addListActionsTool},
		{toolGetAction, conf.ContourActions, false, addGetActionTool},
		{toolCreateJob, conf.ContourJobs, true, addCreateJobTool},
		{toolDeleteJob, conf.ContourJobs, true, addDeleteJobTool},
		{toolSuspendJob, conf.ContourJobs, true, addSuspendJobTool},
		{toolResumeJob, conf.ContourJobs, true, addResumeJobTool},
		{toolRunCronJob, conf.ContourCronJobs, true, addRunCronJobTool},
	}
}

// addTools registers the tools allowed by the configuration
func addTools(server *mcp.Server, client *kretto.Client, toolLog log.Logger, tools conf.ToolsConfiguration, m *metrics.Metrics) {
	server.AddReceivingMiddleware(toolSpanMiddleware(m))

	contours := make(map[string]bool, len(tools.Contours))
	for _, contour := range tools.Contours {
		contours[contour] = true
	}

	writable := make(map[string]bool, len(tools.Write))
	for _, contour := range tools.Write {
		writable[contour] = true
	}

	for _, spec := range toolSpecs() {
		if !contours[spec.contour] || (spec.write && !writable[spec.contour]) {
			continue
		}

		spec.register(server, client, toolLog)
	}
}

// addGetExecutionTool registers kretto_get_execution: the execution result of a task by its id
func addGetExecutionTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolGetExecution,
		Annotations: readAnnotations("Get execution result"),
		Description: "Get the execution result of a kretto task by its id " +
			"(GET /api/v1/executions/{id}). Returns the execution passport: status, rejection, " +
			"deliveryState, duration, startTime, completionTime, recordExpiresAt",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in GetExecutionInput) (*mcp.CallToolResult, oapi.ExecutionResultResponse, error) {
		toolLog := toolLog.With(tracing.LogFields(ctx)...)

		if err := requireTaskID(in.ID); err != nil {
			toolLog.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolGetExecution, "reason", err.Error())

			return nil, oapi.ExecutionResultResponse{}, err
		}

		res, err := client.GetExecution(ctx, in.ID)
		if err != nil {
			toolLog.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolGetExecution, "id", in.ID)

			return nil, oapi.ExecutionResultResponse{}, err
		}

		toolLog.DebugwCtx(ctx, "", "Tool call succeeded", "tool", toolGetExecution, "id", in.ID)

		return nil, *res, nil
	})
}

// addListJobsTool registers kretto_list_jobs: a page of jobs filtered by query parameters
func addListJobsTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolListJobs,
		Annotations: readAnnotations("List jobs"),
		Description: "List kretto jobs filtered by query parameters (GET /api/v1/jobs). " +
			"Returns a page: items, page, page_size, total. Without filters the first page of " +
			"all jobs is returned",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListJobsInput) (*mcp.CallToolResult, oapi.JobPage, error) {
		toolLog := toolLog.With(tracing.LogFields(ctx)...)

		if err := requirePositivePaging(in.Page, in.PageSize); err != nil {
			toolLog.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolListJobs, "reason", err.Error())

			return nil, oapi.JobPage{}, err
		}

		params := oapi.ListJobsParams{
			Action:   optionalString(in.Action),
			State:    optionalString(in.State),
			Id:       optionalString(in.ID),
			Trigger:  optionalString(in.Trigger),
			Page:     optionalInt(in.Page),
			PageSize: optionalInt(in.PageSize),
		}

		res, err := client.ListJobs(ctx, params)
		if err != nil {
			toolLog.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolListJobs)

			return nil, oapi.JobPage{}, err
		}

		toolLog.DebugwCtx(ctx, "", "Tool call succeeded", "tool", toolListJobs, "total", res.Total)

		return nil, *res, nil
	})
}

// addGetJobTool registers kretto_get_job: the current state of the Job created for the task id
func addGetJobTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolGetJob,
		Annotations: readAnnotations("Get job"),
		Description: "Get the current state of the Job created for the task id " +
			"(GET /api/v1/jobs/{id}). Returns the live job state: state, state_kube, terminal, " +
			"suspend, duration, duration_text, reason",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in GetJobInput) (*mcp.CallToolResult, oapi.JobResponse, error) {
		toolLog := toolLog.With(tracing.LogFields(ctx)...)

		if err := requireTaskID(in.ID); err != nil {
			toolLog.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolGetJob, "reason", err.Error())

			return nil, oapi.JobResponse{}, err
		}

		res, err := client.GetJob(ctx, in.ID)
		if err != nil {
			toolLog.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolGetJob, "id", in.ID)

			return nil, oapi.JobResponse{}, err
		}

		toolLog.DebugwCtx(ctx, "", "Tool call succeeded", "tool", toolGetJob, "id", in.ID)

		return nil, *res, nil
	})
}

// addListCronJobsTool registers kretto_list_cronjobs: a page of cron jobs filtered by query parameters
func addListCronJobsTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolListCronJobs,
		Annotations: readAnnotations("List cron jobs"),
		Description: "List kretto cron jobs filtered by query parameters (GET /api/v1/cronjobs). " +
			"Returns a page: items, page, page_size, total",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListCronJobsInput) (*mcp.CallToolResult, oapi.CronJobPage, error) {
		toolLog := toolLog.With(tracing.LogFields(ctx)...)

		if err := requirePositivePaging(in.Page, in.PageSize); err != nil {
			toolLog.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolListCronJobs, "reason", err.Error())

			return nil, oapi.CronJobPage{}, err
		}

		params := oapi.ListCronJobsParams{
			Action:   optionalString(in.Action),
			State:    optionalString(in.State),
			Page:     optionalInt(in.Page),
			PageSize: optionalInt(in.PageSize),
		}

		res, err := client.ListCronJobs(ctx, params)
		if err != nil {
			toolLog.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolListCronJobs)

			return nil, oapi.CronJobPage{}, err
		}

		toolLog.DebugwCtx(ctx, "", "Tool call succeeded", "tool", toolListCronJobs, "total", res.Total)

		return nil, *res, nil
	})
}

func addListActionsTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolListActions,
		Annotations: readAnnotations("List Actions"),
		Description: "List kretto Actions (GET /api/v1/actions): a page of Action summaries with " +
			"name, enabled, manual_run, limit, schedule and payload_fields (the payload JSON paths " +
			"the Action extracts), plus page, page_size, total. Use the Action name as the type of " +
			"kretto_create_job; kretto_get_action returns one Action with its domain spec",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListActionsInput) (*mcp.CallToolResult, oapi.ActionSummaryPage, error) {
		toolLog := toolLog.With(tracing.LogFields(ctx)...)

		if err := requirePositivePaging(in.Page, in.PageSize); err != nil {
			toolLog.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolListActions, "reason", err.Error())

			return nil, oapi.ActionSummaryPage{}, err
		}

		params := oapi.ListActionsParams{
			Name:     optionalString(in.Name),
			Enabled:  in.Enabled,
			Page:     optionalInt(in.Page),
			PageSize: optionalInt(in.PageSize),
		}

		res, err := client.ListActions(ctx, params)
		if err != nil {
			toolLog.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolListActions)

			return nil, oapi.ActionSummaryPage{}, err
		}

		toolLog.DebugwCtx(ctx, "", "Tool call succeeded", "tool", toolListActions, "total", res.Total)

		return nil, *res, nil
	})
}

// addGetActionTool registers kretto_get_action: one Action looked up by its exact name with the domain spec
func addGetActionTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolGetAction,
		Annotations: readAnnotations("Get Action"),
		Description: "Get a kretto Action by its exact name (GET /api/v1/actions?name=<name>&view=full): " +
			"the summary fields (enabled, manual_run, limit, schedule, payload_fields) plus the " +
			"domain spec (container, environment, volumes, delivery). Use payload_fields to build " +
			"the payload of kretto_create_job",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in GetActionInput) (*mcp.CallToolResult, oapi.ActionSummary, error) {
		toolLog := toolLog.With(tracing.LogFields(ctx)...)

		if err := requireActionName(in.Name); err != nil {
			toolLog.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolGetAction, "reason", err.Error())

			return nil, oapi.ActionSummary{}, err
		}

		res, err := client.GetAction(ctx, in.Name)
		if err != nil {
			toolLog.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolGetAction, "name", in.Name)

			return nil, oapi.ActionSummary{}, err
		}

		toolLog.DebugwCtx(ctx, "", "Tool call succeeded", "tool", toolGetAction, "name", in.Name)

		return nil, *res, nil
	})
}

// addCreateJobTool registers kretto_create_job: admit and enqueue a task
func addCreateJobTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolCreateJob,
		Annotations: writeAnnotations("Create job", false, true),
		Description: "Admit and enqueue a kretto task (POST /api/v1/jobs). The task id is chosen " +
			"by the caller and becomes the job name, so a retry with the same id is idempotent " +
			"(duplicate=true, no second execution). Returns the admission receipt: id, type, " +
			"status, message, duplicate.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in CreateJobInput) (*mcp.CallToolResult, oapi.CreateJobResponse, error) {
		audit := auditLogger(toolLog, req).With(tracing.LogFields(ctx)...)

		if err := requireTaskID(in.ID); err != nil {
			audit.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolCreateJob, "reason", err.Error())

			return nil, oapi.CreateJobResponse{}, err
		}

		if err := requireTaskType(in.Type); err != nil {
			audit.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolCreateJob, "reason", err.Error())

			return nil, oapi.CreateJobResponse{}, err
		}

		task := oapi.JobTask{
			Id:      in.ID,
			Type:    in.Type,
			UserId:  in.UserID,
			Payload: in.Payload,
			Meta:    in.Meta,
		}

		if traceParent := tracing.TraceParent(ctx); traceParent != "" {
			task.TraceContext = &oapi.TraceContext{Traceparent: traceParent}
		}

		res, err := client.CreateJob(ctx, task)
		if err != nil {
			audit.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolCreateJob, "id", in.ID, "type", in.Type)

			return nil, oapi.CreateJobResponse{}, err
		}

		audit.InfowCtx(ctx, "", "Tool call succeeded", "tool", toolCreateJob, "id", in.ID, "type", in.Type, "duplicate", res.Duplicate, "status", res.Status)

		return nil, *res, nil
	})
}

// addJobActionTool registers a job control tool (delete, suspend, resume)
func addJobActionTool(server *mcp.Server, toolLog log.Logger, tool, description string, annotations *mcp.ToolAnnotations, call func(ctx context.Context, id string) (string, error)) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        tool,
		Description: description,
		Annotations: annotations,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in JobActionInput) (*mcp.CallToolResult, JobActionResponse, error) {
		audit := auditLogger(toolLog, req).With(tracing.LogFields(ctx)...)

		if err := requireTaskID(in.ID); err != nil {
			audit.WarnwCtx(ctx, "", "Tool call rejected", "tool", tool, "reason", err.Error())

			return nil, JobActionResponse{}, err
		}

		res, err := call(ctx, in.ID)
		if err != nil {
			audit.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", tool, "id", in.ID)

			return nil, JobActionResponse{}, err
		}

		audit.InfowCtx(ctx, "", "Tool call succeeded", "tool", tool, "id", in.ID)

		return nil, JobActionResponse{
			ID:      in.ID,
			Message: res,
		}, nil
	})
}

// addDeleteJobTool registers kretto_delete_job: delete the Job created for the task id
func addDeleteJobTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	addJobActionTool(server, toolLog, toolDeleteJob,
		"Request deletion of the Job created for the task id (DELETE /api/v1/jobs/{id}). "+
			"200 means the deletion is accepted: the Job may still exist until cleanup finishes, "+
			"so poll kretto_get_job until 404. 404 means the Job is already gone. "+
			"Returns the task id and message kretto answered with.",
		writeAnnotations("Delete job", true, true),
		client.DeleteJob)
}

// addSuspendJobTool registers kretto_suspend_job: suspend the running Job
func addSuspendJobTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	addJobActionTool(server, toolLog, toolSuspendJob,
		"Suspend the running Job created for the task id (POST /api/v1/jobs/{id}/suspend). "+
			"409 means the Job is already in a terminal state. "+
			"Returns the task id and the message kretto answered with.",
		writeAnnotations("Suspend job", false, true),
		client.SuspendJob)
}

// addResumeJobTool registers kretto_resume_job: resume the suspended Job
func addResumeJobTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	addJobActionTool(server, toolLog, toolResumeJob,
		"Resume the suspended Job created for the task id (POST /api/v1/jobs/{id}/resume). "+
			"409 means the Job is already in a terminal state. "+
			"Returns the task id and the message kretto answered with.",
		writeAnnotations("Resume job", false, true),
		client.ResumeJob)
}

// addRunCronJobTool registers kretto_run_cronjob: a manual run of a cron job by its name
func addRunCronJobTool(server *mcp.Server, client *kretto.Client, toolLog log.Logger) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        toolRunCronJob,
		Annotations: writeAnnotations("Run CronJob", false, false),
		Description: "Start a manual run of a kretto CronJob by its name " +
			"(POST /api/v1/cronjobs/{name}/run). Returns the run receipt: id, cronjob, type, " +
			"requestedAt, status, message; poll the result with kretto_get_execution by that id.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in RunCronJobInput) (*mcp.CallToolResult, oapi.RunCronJobResponse, error) {
		audit := auditLogger(toolLog, req).With(tracing.LogFields(ctx)...)

		if err := requireCronJobName(in.Name); err != nil {
			audit.WarnwCtx(ctx, "", "Tool call rejected", "tool", toolRunCronJob, "reason", err.Error())

			return nil, oapi.RunCronJobResponse{}, err
		}

		res, err := client.RunCronJob(ctx, in.Name)
		if err != nil {
			audit.With(errorFields(err)...).ErrorwCtx(ctx, "", "Tool call failed", "tool", toolRunCronJob, "name", in.Name)

			return nil, oapi.RunCronJobResponse{}, err
		}

		audit.InfowCtx(ctx, "", "Tool call succeeded", "tool", toolRunCronJob, "name", in.Name, "id", res.Id, "status", res.Status)

		return nil, *res, nil
	})
}

// errorFields returns the log key/value pairs of a kretto failure
func errorFields(err error) []any {
	fields := []any{"error", err}

	var apiErr *kretto.APIError
	if errors.As(err, &apiErr) && apiErr.Body != "" {
		fields = append(fields, "kretto_body", apiErr.Body)
	}

	return fields
}

// auditLogger binds the MCP client identity to the tool logger
func auditLogger(toolLog log.Logger, req *mcp.CallToolRequest) log.Logger {
	name, version := clientInfo(req)

	return toolLog.With("client_name", name, "client_version", version, "user_agent", clientUserAgent(req))
}

// requireCronJobName rejects an empty CronJob name before any HTTP request is sent
func requireCronJobName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("name is required: empty CronJob name is not accepted")
	}

	return nil
}

// requireActionName rejects an empty Action name before any HTTP request is sent
func requireActionName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("name is required: empty Action name is not accepted")
	}

	return nil
}

// readAnnotations returns the annotations of a read-only tool: it never changes kretto and its
// world is closed (one kretto installation)
func readAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:         title,
		ReadOnlyHint:  true,
		OpenWorldHint: boolPtr(false),
	}
}

// writeAnnotations returns the annotations of a write tool. destructive marks a call that removes
// data; idempotent marks a call whose repeat has no additional effect
func writeAnnotations(title string, destructive, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		DestructiveHint: boolPtr(destructive),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(false),
	}
}

// boolPtr returns a pointer to v: the annotation hints are optional pointer fields
func boolPtr(v bool) *bool {
	return &v
}

// toolSpanMiddleware starts the server span of a tool call and observes the tool call metrics
func toolSpanMiddleware(m *metrics.Metrics) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != methodCallTool {
				return next(ctx, method, req)
			}

			tool := ""
			if callReq, ok := req.(*mcp.CallToolRequest); ok && callReq.Params != nil {
				tool = callReq.Params.Name
			}

			start := time.Now()

			ctx, span := tracing.StartToolSpan(ctx, tool)
			defer span.End()

			res, err := next(ctx, method, req)

			result := "ok"

			switch {
			case err != nil:
				span.RecordError(err)
				span.SetStatus(codes.Error, err.Error())
				result = "error"

			case isToolError(res):
				span.SetStatus(codes.Error, "tool call failed")
				result = "error"
			}

			m.ObserveToolCall(tool, result, time.Since(start))

			return res, err
		}
	}
}

// isToolError reports whether the tool call result is a tool error
func isToolError(res mcp.Result) bool {
	callRes, ok := res.(*mcp.CallToolResult)

	return ok && callRes.IsError
}

// clientUserAgent returns the User-Agent header of the MCP HTTP request
func clientUserAgent(req *mcp.CallToolRequest) string {
	if req == nil {
		return ""
	}

	extra := req.GetExtra()
	if extra == nil {
		return ""
	}

	return extra.Header.Get("User-Agent")
}
