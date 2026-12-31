package kretto

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"kretto-mcp/internal/kretto/oapi"
	"kretto-mcp/internal/tracing"
)

const (
	// DefaultTimeout is the timeout of a single HTTP request to kretto
	DefaultTimeout = 30 * time.Second
)

// Client is a kretto HTTP API client
type Client struct {
	api *oapi.ClientWithResponses
}

// APIError is a non-2xx answer of the kretto API
type APIError struct {
	Status int
	// Reason is the machine-readable refusal code from ErrorResponse.reason, when present
	Reason string
	// Message is the human-readable explanation from ErrorResponse.message, when present
	Message string
	// Body is the raw response body as is
	Body string
}

// RequestObserver observes the outgoing requests of the client (metrics)
type RequestObserver interface {
	ObserveKrettoRequest(method, path string, status int, duration time.Duration)
}

// observingTransport reports every outgoing request to the observer
type observingTransport struct {
	next     http.RoundTripper
	observer RequestObserver
}

// clientConfig collects the optional client settings
type clientConfig struct {
	observer RequestObserver
}

// Option configures the client
type Option func(*clientConfig)

// contextKey is the type of the context keys of the package
type contextKey struct{}

// tokenCtxKey carries the kretto token of one request instead of the configured one
var tokenCtxKey = &contextKey{}

// NewClient creates a client
func NewClient(baseURL, configuredToken string, options ...Option) (*Client, error) {
	cfg := clientConfig{}
	for _, option := range options {
		option(&cfg)
	}

	transport := http.RoundTripper(tracing.NewTransport(nil))
	if cfg.observer != nil {
		transport = observingTransport{
			next:     transport,
			observer: cfg.observer,
		}
	}

	opts := []oapi.ClientOption{
		oapi.WithHTTPClient(&http.Client{
			Timeout:   DefaultTimeout,
			Transport: transport,
		}),
		oapi.WithRequestEditorFn(func(ctx context.Context, req *http.Request) error {
			req.Header.Set("Accept", "application/json")
			if token := requestToken(ctx, configuredToken); token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}

			return nil
		}),
	}

	api, err := oapi.NewClientWithResponses(strings.TrimRight(baseURL, "/"), opts...)
	if err != nil {
		return nil, fmt.Errorf("creating kretto client: %w", err)
	}

	return &Client{
		api: api,
	}, nil
}

// Error renders the error for the agent
func (e *APIError) Error() string {
	if e.Status >= http.StatusInternalServerError {
		return fmt.Sprintf("kretto API: HTTP %d", e.Status)
	}

	switch {
	case e.Reason != "" && e.Message != "":
		return fmt.Sprintf("kretto API: HTTP %d (%s): %s", e.Status, e.Reason, e.Message)

	case e.Reason != "":
		return fmt.Sprintf("kretto API: HTTP %d (%s)", e.Status, e.Reason)

	case e.Message != "":
		return fmt.Sprintf("kretto API: HTTP %d: %s", e.Status, e.Message)

	default:
		return fmt.Sprintf("kretto API: HTTP %d", e.Status)
	}
}

// GetExecution returns the execution result of a task: GET /api/v1/executions/{id}
func (c *Client) GetExecution(ctx context.Context, id string) (*oapi.ExecutionResultResponse, error) {
	operation := "GET /api/v1/executions/" + id

	resp, err := c.api.GetExecutionResultWithResponse(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
}

// ListJobs returns a page of jobs: GET /api/v1/jobs
func (c *Client) ListJobs(ctx context.Context, params oapi.ListJobsParams) (*oapi.JobPage, error) {
	const operation = "GET /api/v1/jobs"

	resp, err := c.api.ListJobsWithResponse(ctx, &params)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
}

// GetJob returns the current state of the job created for the task id: GET /api/v1/jobs/{id}
func (c *Client) GetJob(ctx context.Context, id string) (*oapi.JobResponse, error) {
	operation := "GET /api/v1/jobs/" + id

	resp, err := c.api.GetJobWithResponse(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
}

// ListCronJobs returns a page of cron jobs: GET /api/v1/cronjobs
func (c *Client) ListCronJobs(ctx context.Context, params oapi.ListCronJobsParams) (*oapi.CronJobPage, error) {
	const operation = "GET /api/v1/cronjobs"

	resp, err := c.api.ListCronJobsWithResponse(ctx, &params)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
}

// CreateJob admits and enqueues a task: POST /api/v1/jobs. The task id is chosen by the caller
func (c *Client) CreateJob(ctx context.Context, task oapi.JobTask) (*oapi.CreateJobResponse, error) {
	const operation = "POST /api/v1/jobs"

	resp, err := c.api.CreateJobWithResponse(ctx, task)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusCreated, resp.StatusCode(), resp.JSON201, resp.Body)
}

// DeleteJob requests deletion of the job created for the task id: DELETE /api/v1/jobs/{id}
func (c *Client) DeleteJob(ctx context.Context, id string) (string, error) {
	operation := "DELETE /api/v1/jobs/" + id

	resp, err := c.api.DeleteJobWithResponse(ctx, id)
	if err != nil {
		return "", fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return jobActionResponse(operation, resp.StatusCode(), resp.JSON200, resp.Body)
}

// SuspendJob suspends the running job created for the task id: POST /api/v1/jobs/{id}/suspend
func (c *Client) SuspendJob(ctx context.Context, id string) (string, error) {
	operation := "POST /api/v1/jobs/" + id + "/suspend"

	resp, err := c.api.SuspendJobWithResponse(ctx, id)
	if err != nil {
		return "", fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return jobActionResponse(operation, resp.StatusCode(), resp.JSON200, resp.Body)
}

// ResumeJob resumes the suspended job created for the task id: POST /api/v1/jobs/{id}/resume
func (c *Client) ResumeJob(ctx context.Context, id string) (string, error) {
	operation := "POST /api/v1/jobs/" + id + "/resume"

	resp, err := c.api.ResumeJobWithResponse(ctx, id)
	if err != nil {
		return "", fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return jobActionResponse(operation, resp.StatusCode(), resp.JSON200, resp.Body)
}

// RunCronJob starts a manual run of the cron job by its name: POST /api/v1/cronjobs/{name}/run
func (c *Client) RunCronJob(ctx context.Context, name string) (*oapi.RunCronJobResponse, error) {
	operation := "POST /api/v1/cronjobs/" + name + "/run"

	resp, err := c.api.RunCronJobWithResponse(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusCreated, resp.StatusCode(), resp.JSON201, resp.Body)
}

// ListActions returns a page of Actions visible in the namespace: GET /api/v1/actions
func (c *Client) ListActions(ctx context.Context, params oapi.ListActionsParams) (*oapi.ActionSummaryPage, error) {
	const operation = "GET /api/v1/actions"

	resp, err := c.api.ListActionsWithResponse(ctx, &params)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(string(operation), http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
}

// GetAction returns the Action with its domain spec: GET /api/v1/actions?name=<name>&view=full
func (c *Client) GetAction(ctx context.Context, name string) (*oapi.ActionSummary, error) {
	const operation = "GET /api/v1/actions"

	view := oapi.Full
	params := oapi.ListActionsParams{
		Name: &name,
		View: &view,
	}

	resp, err := c.api.ListActionsWithResponse(ctx, &params)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	page, err := okResponse(operation, http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
	if err != nil {
		return nil, err
	}

	if len(page.Items) == 0 {
		return nil, fmt.Errorf("action %q not found", name)
	}

	return &page.Items[0], nil
}

// AuthStatus reports how kretto authenticates the caller: GET /api/v1/auth/status
func (c *Client) AuthStatus(ctx context.Context) (*oapi.AuthStatusResponse, error) {
	const operation = "GET /api/v1/auth/status"

	resp, err := c.api.GetAuthStatusWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("kretto request %s: %w", operation, err)
	}

	return okResponse(operation, http.StatusOK, resp.StatusCode(), resp.JSON200, resp.Body)
}

// newAPIError builds *APIError from a non-2xx answer
func newAPIError(status int, body []byte) *APIError {
	apiErr := &APIError{
		Status: status,
		Body:   strings.TrimSpace(string(body)),
	}

	var payload oapi.ErrorResponse
	if err := json.Unmarshal(body, &payload); err == nil {
		if payload.Reason != nil {
			apiErr.Reason = *payload.Reason
		}

		if payload.Message != nil {
			apiErr.Message = *payload.Message
		}
	}

	return apiErr
}

// okResponse returns the decoded 200 payload or converts a non-2xx answer into *APIError
func okResponse[T any](operation string, wantStatus, status int, payload *T, body []byte) (*T, error) {
	if status == wantStatus {
		if payload == nil {
			return nil, fmt.Errorf("kretto response %s: unexpected body: %s", operation, strings.TrimSpace(string(body)))
		}

		return payload, nil
	}

	return nil, newAPIError(status, body)
}

// jobActionResponse unwraps the 200 answer of a job control call (delete, suspend, resume)
func jobActionResponse(operation string, status int, payload *string, body []byte) (string, error) {
	message, err := okResponse(operation, http.StatusOK, status, payload, body)
	if err != nil {
		return "", err
	}

	return *message, nil
}

// WithToken returns a context that carries the kretto bearer token of one request
func WithToken(ctx context.Context, token string) context.Context {
	if token == "" {
		return ctx
	}

	return context.WithValue(ctx, tokenCtxKey, token)
}

// WithObserver makes the client report every outgoing request to the observer
func WithObserver(observer RequestObserver) Option {
	return func(c *clientConfig) {
		c.observer = observer
	}
}

// requestToken returns the token of the request context, or the configured one when there is none
func requestToken(ctx context.Context, configured string) string {
	if token, ok := ctx.Value(tokenCtxKey).(string); ok && token != "" {
		return token
	}

	return configured
}

// RoundTrip calls the wrapped transport and reports the request to the observer
func (t observingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()

	resp, err := t.next.RoundTrip(req)

	status := 0
	if resp != nil {
		status = resp.StatusCode
	}

	t.observer.ObserveKrettoRequest(req.Method, req.URL.Path, status, time.Since(start))

	return resp, err
}
