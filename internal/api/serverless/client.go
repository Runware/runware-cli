// Package serverless is a thin wrapper around the OpenAPI-generated client for
// the Runware Serverless control-plane API (api.serverless.runware.ai).
//
// api/serverless/openapi.yaml is serverless's published bundle, never its
// source openapi.yaml. Sync it and regenerate the client with:
//
//	make sync-serverless-spec SERVERLESS_DIR=../serverless
package serverless

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/serverless/gen"
	"github.com/runware/runware-cli/internal/api/transport"
)

// defaultTimeout bounds a single REST request.
const defaultTimeout = 30 * time.Second

// createAppTimeout bounds createApp, which uploads a base64 zip and can
// exceed the default request timeout on slow links or larger codebases.
const createAppTimeout = 5 * time.Minute

// invokeSyncTimeout bounds startSyncTask. It must exceed the platform wait
// window so a 202 with the accepted task is received; a client-side timeout
// would lose the response and force a resubmit (a second billable run unless
// the same client task id is reused).
const invokeSyncTimeout = 5 * time.Minute

// GpuType is the public catalog entry for a supported GPU type.
type GpuType = gen.GpuType

// App is a serverless application.
type App = gen.App

// AppHealth is the platform's last observed verdict on an app's ability to serve.
type AppHealth = gen.AppHealth

// AppCreate is the request body for createApp.
type AppCreate = gen.AppCreate

// AppSourceType selects the version creation path (`code` or `container`).
type AppSourceType = gen.AppSourceType

// AppSourceUpsert selects the initial version creation path.
type AppSourceUpsert = gen.AppSourceUpsert

// CodeSourceUpsert is a code-based app source.
type CodeSourceUpsert = gen.CodeSourceUpsert

// CodebaseSource is the zipped customer code payload.
type CodebaseSource = gen.CodebaseSource

// ContainerSource is a Dockerfile + container.yaml archive identified by sourceId.
type ContainerSource = gen.ContainerSource

// AppVolume is a cache in the deprecated volumes list of an app create: a
// node-local directory mounted into the application.
type AppVolume = gen.AppVolume

// VolumeMount is one entry of an app's mounts: a Shared Volume mounted
// read-only into the application's workers, or a node-local cache.
type VolumeMount = gen.VolumeMount

// VolumeMountKindVolume is a mounts entry that mounts a Shared Volume.
const VolumeMountKindVolume = gen.VolumeMountKindVolume

// VolumeMountKindCache is a mounts entry that declares a node-local cache.
const VolumeMountKindCache = gen.VolumeMountKindCache

// VolumeWorkerMount is one Shared Volume as a worker mounted it, with the
// digest of the files it prepared.
type VolumeWorkerMount = gen.VolumeWorkerMount

// WorkerConfig is the live worker configuration on an app.
type WorkerConfig = gen.WorkerConfig

// WorkerConfigCreate is the worker configuration supplied at create time.
type WorkerConfigCreate = gen.WorkerConfigCreate

// AppUpdate is the request body for updateApp.
type AppUpdate = gen.AppUpdate

// WorkerConfigPatch is a partial worker configuration for updateApp.
type WorkerConfigPatch = gen.WorkerConfigPatch

// DeployRequest is the request body for DeployVersion.
type DeployRequest = gen.DeployRequest

// ListAppsParams are optional filters for ListApps.
type ListAppsParams = gen.ListAppsParams

// ListEndpointsParams are optional filters for ListEndpoints.
type ListEndpointsParams = gen.ListEndpointsParams

// ListVersionsParams are optional filters for ListVersions.
type ListVersionsParams = gen.ListVersionsParams

// ListBuildsParams are optional filters for ListBuilds.
type ListBuildsParams = gen.ListBuildsParams

// Build is a code build or container validation for an app.
type Build = gen.Build

// BuildStatus is a build lifecycle status.
type BuildStatus = gen.BuildStatus

const (
	BuildStatusBuilding BuildStatus = gen.BuildStatusBuilding
	BuildStatusFailed   BuildStatus = gen.BuildStatusFailed
	BuildStatusQueued   BuildStatus = gen.BuildStatusQueued
	BuildStatusReady    BuildStatus = gen.BuildStatusReady
)

// ListWorkersParams are optional filters for ListWorkers.
type ListWorkersParams = gen.ListWorkersParams

// AppEvent is a deploy, scaling, audit, or error event on an app.
type AppEvent = gen.AppEvent

// AppEventType is an AppEvent.type value.
type AppEventType = gen.AppEventType

// ListAppEventsParams are optional filters for ListAppEvents.
type ListAppEventsParams = gen.ListAppEventsParams

// Task is a serverless invocation.
type Task = gen.Task

// TaskStatus is a task lifecycle status.
type TaskStatus = gen.TaskStatus

// TaskPayload is the JSON object forwarded to an endpoint handler.
// It is the TaskInvocation.payload member, not the request body itself.
type TaskPayload = map[string]any

// ListTasksParams are optional filters for ListTasks.
type ListTasksParams = gen.ListTasksParams

const (
	TaskStatusPending   TaskStatus = gen.TaskStatusPending
	TaskStatusCompleted TaskStatus = gen.TaskStatusCompleted
	TaskStatusFailed    TaskStatus = gen.TaskStatusFailed
	TaskStatusCanceled  TaskStatus = gen.TaskStatusCanceled
)

// Endpoint is an app HTTP endpoint.
type Endpoint = gen.Endpoint

// EndpointRuntime is latest-window traffic for one endpoint.
type EndpointRuntime = gen.EndpointRuntime

// Version is a deployed application version.
type Version = gen.Version

// Worker is a runtime worker instance.
type Worker = gen.Worker

// AppStatus is an app lifecycle status.
type AppStatus = gen.AppStatus

const (
	AppStatusActive       AppStatus = gen.AppStatusActive
	AppStatusDeleted      AppStatus = gen.AppStatusDeleted
	AppStatusDeleting     AppStatus = gen.AppStatusDeleting
	AppStatusFailed       AppStatus = gen.AppStatusFailed
	AppStatusInitializing AppStatus = gen.AppStatusInitializing
	AppStatusStopped      AppStatus = gen.AppStatusStopped
	AppStatusStopping     AppStatus = gen.AppStatusStopping
)

// AppSort is a listApps ordering.
type AppSort = gen.AppSort

const (
	AppSortCreatedAt AppSort = gen.CreatedAt
	AppSortName      AppSort = gen.Name
)

// WorkerStatus is a worker lifecycle status.
type WorkerStatus = gen.WorkerStatus

// WorkerStateFilter selects whether listWorkers includes terminal stopped rows.
type WorkerStateFilter = gen.WorkerStateFilter

const (
	WorkerStateFilterAll  WorkerStateFilter = gen.WorkerStateFilterAll
	WorkerStateFilterLive WorkerStateFilter = gen.WorkerStateFilterLive
)

// Limit is a page size for cursor-paginated list endpoints.
type Limit = gen.Limit

// Cursor is an opaque pagination cursor.
type Cursor = gen.Cursor

// Page is one page of results from a cursor-paginated list endpoint.
type Page[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"nextCursor,omitempty"`
}

const (
	// AppSourceTypeCode is appSource.type = "code".
	AppSourceTypeCode = gen.Code
	// AppSourceTypeContainer is appSource.type = "container".
	AppSourceTypeContainer = gen.Container
)

func pageOf[T any](data *[]T, nextCursor *string) Page[T] {
	if data == nil || *data == nil {
		return Page[T]{
			Data:       []T{},
			NextCursor: nextCursor,
		}
	}
	return Page[T]{
		Data:       *data,
		NextCursor: nextCursor,
	}
}

// EnvironmentName names one of the organization's environments.
type EnvironmentName = gen.EnvironmentName

// EnvironmentNamePattern is the API's EnvironmentName rule.
var EnvironmentNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ErrEnvironmentName rejects a name EnvironmentNamePattern does not match.
var ErrEnvironmentName = errors.New("environment name must be 1-63 lowercase letters, digits, hyphens, underscores or periods, starting with a letter or digit")

// ProductionEnvironment is the environment the API addresses when a request
// names none.
const ProductionEnvironment = "production"

// Environment is a deployment context that holds one copy of each app deployed to it.
type Environment = gen.Environment

// Client talks to the Serverless control-plane REST API.
type Client struct {
	apiKey  string
	baseURL string
	doer    gen.HttpRequestDoer
	inner   *gen.ClientWithResponses
	logger  *slog.Logger
	// environment selects the copy every app, secret and usage wrapper
	// addresses, and those wrappers overwrite params.Environment with it. Empty
	// sends no parameter, which the API reads as production.
	environment EnvironmentName
}

// WithEnvironment returns a client whose app-scoped requests address the
// app's copy in the named environment.
func (c *Client) WithEnvironment(name EnvironmentName) *Client {
	scoped := *c
	scoped.environment = name
	return &scoped
}

func (c *Client) environmentParam() *gen.AppEnvironment {
	if c.environment == "" {
		return nil
	}
	name := c.environment
	return &name
}

// NewClient creates a Serverless API client for the given API key and base URL.
func NewClient(apiKey, baseURL string, logger *slog.Logger) *Client {
	return newClient(apiKey, baseURL, logger, &http.Client{Timeout: defaultTimeout})
}

func newClient(apiKey, baseURL string, logger *slog.Logger, httpClient gen.HttpRequestDoer) *Client {
	base := strings.TrimSuffix(baseURL, "/") + "/"
	return &Client{
		apiKey:  apiKey,
		baseURL: base,
		doer:    httpClient,
		inner:   newGeneratedClient(apiKey, base, httpClient),
		logger:  logger,
	}
}

func newGeneratedClient(apiKey, baseURL string, httpClient gen.HttpRequestDoer) *gen.ClientWithResponses {
	ua := userAgent()
	inner, err := gen.NewClientWithResponses(
		baseURL,
		gen.WithHTTPClient(httpClient),
		gen.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+apiKey)
			req.Header.Set("User-Agent", ua)
			req.Header.Set("Accept", "application/json")
			return nil
		}),
	)
	if err != nil {
		// NewClientWithResponses only fails if an option returns an error;
		// our options do not, so treat this as a programmer error.
		panic(fmt.Sprintf("serverless client: %v", err))
	}
	return inner
}

// createInner returns a generated client suitable for createApp.
func (c *Client) createInner() *gen.ClientWithResponses {
	return c.innerWithMinTimeout(createAppTimeout)
}

// innerWithMinTimeout returns the generated client, cloning the HTTP client
// when its Timeout is shorter than minTimeout. A zero Timeout (no deadline) is left
// unchanged.
func (c *Client) innerWithMinTimeout(minTimeout time.Duration) *gen.ClientWithResponses {
	doer := doerWithMinTimeout(c.doer, minTimeout)
	if doer == c.doer {
		return c.inner
	}
	return newGeneratedClient(c.apiKey, c.baseURL, doer)
}

// doerWithMinTimeout returns doer, or a clone of it with minTimeout when it is
// an *http.Client whose Timeout is shorter. A zero Timeout (no deadline) is
// left unchanged.
func doerWithMinTimeout(doer gen.HttpRequestDoer, minTimeout time.Duration) gen.HttpRequestDoer {
	hc, ok := doer.(*http.Client)
	if !ok || hc.Timeout == 0 || hc.Timeout >= minTimeout {
		return doer
	}
	cloned := *hc
	cloned.Timeout = minTimeout
	return &cloned
}

// innerWithTimeout returns a generated client over a clone of the HTTP client
// with the given whole-request timeout; zero removes the deadline.
func (c *Client) innerWithTimeout(timeout time.Duration) *gen.ClientWithResponses {
	hc, ok := c.doer.(*http.Client)
	if !ok {
		return c.inner
	}
	cloned := *hc
	cloned.Timeout = timeout
	return newGeneratedClient(c.apiKey, c.baseURL, &cloned)
}

// ListGpuTypes returns the catalog of supported GPU types and their pricing.
func (c *Client) ListGpuTypes(ctx context.Context) ([]GpuType, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.ListGpuTypesWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("list GPU types: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("list GPU types: empty 200 response")
		}
		return resp.JSON200.Data, nil
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListEnvironments returns the organization's environments.
func (c *Client) ListEnvironments(ctx context.Context) ([]Environment, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.ListEnvironmentsWithResponse(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	if resp.StatusCode() != http.StatusOK {
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
	if resp.JSON200 == nil {
		return nil, fmt.Errorf("list environments: empty 200 response")
	}
	return resp.JSON200.Data, nil
}

// GetEnvironment returns one of the organization's environments by name.
func (c *Client) GetEnvironment(ctx context.Context, name EnvironmentName) (*Environment, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.GetEnvironmentWithResponse(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	if resp.StatusCode() != http.StatusOK {
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
	if resp.JSON200 == nil {
		return nil, fmt.Errorf("get environment: empty 200 response")
	}
	return resp.JSON200, nil
}

// CreateApp creates a new app and starts its initial rollout.
func (c *Client) CreateApp(ctx context.Context, body AppCreate) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.createInner().CreateAppWithResponse(ctx, &gen.CreateAppParams{
		Environment: c.environmentParam(),
	}, body)
	if err != nil {
		return nil, fmt.Errorf("create app: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusCreated:
		if resp.JSON201 == nil {
			return nil, fmt.Errorf("create app: empty 201 response")
		}
		return resp.JSON201, nil
	case http.StatusBadRequest:
		return nil, problemToError(resp.ApplicationproblemJSON400, http.StatusBadRequest)
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusPaymentRequired:
		return nil, problemToError(resp.ApplicationproblemJSON402, http.StatusPaymentRequired)
	case http.StatusForbidden:
		return nil, problemToError(resp.ApplicationproblemJSON403, http.StatusForbidden)
	case http.StatusConflict:
		return nil, problemToError(resp.ApplicationproblemJSON409, http.StatusConflict)
	case http.StatusUnprocessableEntity:
		return nil, problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListApps returns a page of the organization's apps in the client's environment.
func (c *Client) ListApps(ctx context.Context, params ListAppsParams) (Page[App], error) {
	if c.apiKey == "" {
		return Page[App]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListAppsWithResponse(ctx, &params)
	if err != nil {
		return Page[App]{}, fmt.Errorf("list apps: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[App](nil, nil), nil
		}
		return pageOf(resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusBadRequest:
		return Page[App]{}, problemToError(resp.ApplicationproblemJSON400, http.StatusBadRequest)
	case http.StatusUnauthorized:
		return Page[App]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusUnprocessableEntity:
		return Page[App]{}, problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	default:
		return Page[App]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// GetApp returns a single app by ID.
func (c *Client) GetApp(ctx context.Context, appID string) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.GetAppWithResponse(ctx, appID, &gen.GetAppParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("get app: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("get app: empty 200 response")
		}
		return resp.JSON200, nil
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return nil, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// defaultAppPollInterval is used when WaitApp is called with a non-positive interval.
const defaultAppPollInterval = 2 * time.Second

// WaitApp polls getApp until the application leaves initializing/stopping.
// Active is success; failed, stopped, deleting, and deleted are also terminal
// so a create or redeploy wait cannot spin forever. The caller inspects Status.
func (c *Client) WaitApp(ctx context.Context, appID string, interval time.Duration) (*App, error) {
	if interval <= 0 {
		interval = defaultAppPollInterval
	}

	for {
		app, err := c.GetApp(ctx, appID)
		if err != nil {
			return nil, err
		}
		if AppDeployTerminal(app.Status) {
			return app, nil
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// AppDeployTerminal reports whether WaitApp would stop polling for status.
func AppDeployTerminal(status AppStatus) bool {
	switch status {
	case AppStatusActive, AppStatusFailed, AppStatusStopped, AppStatusDeleting, AppStatusDeleted:
		return true
	default:
		return false
	}
}

// UpdateApp patches an app in place. Omitted fields are left unchanged.
// appSource starts a build and records version N+1; name and configuration
// do not replace source.
func (c *Client) UpdateApp(ctx context.Context, appID string, body AppUpdate) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.UpdateAppWithResponse(ctx, appID, &gen.UpdateAppParams{
		Environment: c.environmentParam(),
	}, body)
	if err != nil {
		return nil, fmt.Errorf("update app: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("update app: empty 200 response")
		}
		return resp.JSON200, nil
	case http.StatusBadRequest:
		return nil, problemToError(resp.ApplicationproblemJSON400, http.StatusBadRequest)
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusPaymentRequired:
		return nil, problemToError(resp.ApplicationproblemJSON402, http.StatusPaymentRequired)
	case http.StatusForbidden:
		return nil, problemToError(resp.ApplicationproblemJSON403, http.StatusForbidden)
	case http.StatusNotFound:
		return nil, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	case http.StatusConflict:
		return nil, problemToError(resp.ApplicationproblemJSON409, http.StatusConflict)
	case http.StatusUnprocessableEntity:
		return nil, problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// StopApp accepts a stop and returns the app with status stopping. Worker
// drain is asynchronous.
func (c *Client) StopApp(ctx context.Context, appID string) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.StopAppWithResponse(ctx, appID, &gen.StopAppParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("stop app: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	return acceptedApp("stop app", resp.StatusCode(), resp.JSON202, resp.Body)
}

// ResumeApp accepts a resume and returns the app with status initializing.
// Worker start is asynchronous.
func (c *Client) ResumeApp(ctx context.Context, appID string) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.ResumeAppWithResponse(ctx, appID, &gen.ResumeAppParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("resume app: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	return acceptedApp("resume app", resp.StatusCode(), resp.JSON202, resp.Body)
}

// DeleteApp accepts a soft delete and returns the app with status deleting.
// Router removal and worker drain are asynchronous.
func (c *Client) DeleteApp(ctx context.Context, appID string) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.DeleteAppWithResponse(ctx, appID, &gen.DeleteAppParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("delete app: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	return acceptedApp("delete app", resp.StatusCode(), resp.JSON202, resp.Body)
}

// DeployVersion activates a ready version by number. Worker rollout is
// asynchronous; the 202 App reflects the persisted intent (activeVersionId
// and status), not healthy workers. An older ready number is a rollback.
func (c *Client) DeployVersion(ctx context.Context, appID string, versionNumber int32) (*App, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.DeployVersionWithResponse(ctx, appID, &gen.DeployVersionParams{
		Environment: c.environmentParam(),
	}, DeployRequest{
		VersionNumber: versionNumber,
	})
	if err != nil {
		return nil, fmt.Errorf("deploy version: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	return acceptedApp("deploy version", resp.StatusCode(), resp.JSON202, resp.Body)
}

// acceptedApp returns the 202 app, or the problem the body describes for any other status.
func acceptedApp(op string, status int, app *App, body []byte) (*App, error) {
	if status != http.StatusAccepted {
		return nil, problemFromBody(body, status)
	}
	if app == nil {
		return nil, fmt.Errorf("%s: empty 202 response", op)
	}
	return app, nil
}

// ListEndpoints returns a page of endpoints for an app.
func (c *Client) ListEndpoints(ctx context.Context, appID string, params ListEndpointsParams) (Page[Endpoint], error) {
	if c.apiKey == "" {
		return Page[Endpoint]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListEndpointsWithResponse(ctx, appID, &params)
	if err != nil {
		return Page[Endpoint]{}, fmt.Errorf("list endpoints: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[Endpoint](nil, nil), nil
		}
		return pageOf(resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusUnauthorized:
		return Page[Endpoint]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return Page[Endpoint]{}, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return Page[Endpoint]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// GetEndpoint returns a single endpoint by ID.
func (c *Client) GetEndpoint(ctx context.Context, appID string, endpointID uuid.UUID) (*Endpoint, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.GetEndpointWithResponse(ctx, appID, endpointID, &gen.GetEndpointParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("get endpoint: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("get endpoint: empty 200 response")
		}
		return resp.JSON200, nil
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return nil, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	case http.StatusUnprocessableEntity:
		return nil, problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListVersions returns a page of versions for an app.
func (c *Client) ListVersions(ctx context.Context, appID string, params ListVersionsParams) (Page[Version], error) {
	if c.apiKey == "" {
		return Page[Version]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListVersionsWithResponse(ctx, appID, &params)
	if err != nil {
		return Page[Version]{}, fmt.Errorf("list versions: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[Version](nil, nil), nil
		}
		return pageOf(&resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusUnauthorized:
		return Page[Version]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return Page[Version]{}, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return Page[Version]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// GetVersion returns a single version by number.
func (c *Client) GetVersion(ctx context.Context, appID string, versionNumber int32) (*Version, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.GetVersionWithResponse(ctx, appID, versionNumber, &gen.GetVersionParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("get version: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("get version: empty 200 response")
		}
		return resp.JSON200, nil
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return nil, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// DeleteVersion deletes an unused version. Returns 409 while the version is
// active, is the app's only remaining version, has a non-stopped worker, is
// targeted by a live rollout, or the app is deleting.
func (c *Client) DeleteVersion(ctx context.Context, appID string, versionNumber int32) error {
	if c.apiKey == "" {
		return transport.ErrNoAPIKey
	}

	resp, err := c.inner.DeleteVersionWithResponse(ctx, appID, versionNumber, &gen.DeleteVersionParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return fmt.Errorf("delete version: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, nil)

	switch resp.StatusCode() {
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized:
		return problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusForbidden:
		return problemToError(resp.ApplicationproblemJSON403, http.StatusForbidden)
	case http.StatusNotFound:
		return problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	case http.StatusConflict:
		return problemToError(resp.ApplicationproblemJSON409, http.StatusConflict)
	default:
		return problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListBuilds returns a page of builds for an app.
func (c *Client) ListBuilds(ctx context.Context, appID string, params ListBuildsParams) (Page[Build], error) {
	if c.apiKey == "" {
		return Page[Build]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListBuildsWithResponse(ctx, appID, &params)
	if err != nil {
		return Page[Build]{}, fmt.Errorf("list builds: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[Build](nil, nil), nil
		}
		return pageOf(&resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusUnauthorized:
		return Page[Build]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return Page[Build]{}, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return Page[Build]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// GetBuild returns a single build by ID.
func (c *Client) GetBuild(ctx context.Context, appID string, buildID uuid.UUID) (*Build, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.GetBuildWithResponse(ctx, appID, buildID, &gen.GetBuildParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("get build: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("get build: empty 200 response")
		}
		return resp.JSON200, nil
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return nil, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// DeleteBuild cancels a queued or running build (recorded as superseded) or
// deletes a terminal build that no live version still needs. Returns 409 while
// a live version still references a ready build.
func (c *Client) DeleteBuild(ctx context.Context, appID string, buildID uuid.UUID) error {
	if c.apiKey == "" {
		return transport.ErrNoAPIKey
	}

	resp, err := c.inner.DeleteBuildWithResponse(ctx, appID, buildID, &gen.DeleteBuildParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return fmt.Errorf("delete build: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, nil)

	switch resp.StatusCode() {
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized:
		return problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	case http.StatusConflict:
		return problemToError(resp.ApplicationproblemJSON409, http.StatusConflict)
	case http.StatusUnprocessableEntity:
		return problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	default:
		return problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListWorkers returns a page of workers for an app.
func (c *Client) ListWorkers(ctx context.Context, appID string, params ListWorkersParams) (Page[Worker], error) {
	if c.apiKey == "" {
		return Page[Worker]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListWorkersWithResponse(ctx, appID, &params)
	if err != nil {
		return Page[Worker]{}, fmt.Errorf("list workers: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[Worker](nil, nil), nil
		}
		return pageOf(resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusUnauthorized:
		return Page[Worker]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return Page[Worker]{}, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return Page[Worker]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// GetWorker returns a single worker by ID (the Kubernetes pod UID).
func (c *Client) GetWorker(ctx context.Context, appID string, workerID uuid.UUID) (*Worker, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}

	resp, err := c.inner.GetWorkerWithResponse(ctx, appID, workerID, &gen.GetWorkerParams{
		Environment: c.environmentParam(),
	})
	if err != nil {
		return nil, fmt.Errorf("get worker: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("get worker: empty 200 response")
		}
		return resp.JSON200, nil
	case http.StatusUnauthorized:
		return nil, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return nil, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	case http.StatusUnprocessableEntity:
		return nil, problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	default:
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListAppEvents returns a page of deploy, scaling, audit, and error events for an app.
func (c *Client) ListAppEvents(ctx context.Context, appID string, params ListAppEventsParams) (Page[AppEvent], error) {
	if c.apiKey == "" {
		return Page[AppEvent]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListAppEventsWithResponse(ctx, appID, &params)
	if err != nil {
		return Page[AppEvent]{}, fmt.Errorf("list app events: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[AppEvent](nil, nil), nil
		}
		return pageOf(resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusUnauthorized:
		return Page[AppEvent]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return Page[AppEvent]{}, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	default:
		return Page[AppEvent]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// ListAppErrorsParams filters the request-error page for an app.
type ListAppErrorsParams = gen.ListAppErrorsParams

// ListAppErrorsParamsWindow is the closed set of time windows listAppErrors accepts.
type ListAppErrorsParamsWindow = gen.ListAppErrorsParamsWindow

// ListAppErrorsParamsStatusClass filters listAppErrors by 4xx or 5xx.
type ListAppErrorsParamsStatusClass = gen.ListAppErrorsParamsStatusClass

// ListAppErrors returns one page of failed inference requests for an app.
func (c *Client) ListAppErrors(ctx context.Context, appID string, params ListAppErrorsParams) (Page[LogEntry], error) {
	if c.apiKey == "" {
		return Page[LogEntry]{}, transport.ErrNoAPIKey
	}

	params.Environment = c.environmentParam()
	resp, err := c.inner.ListAppErrorsWithResponse(ctx, appID, &params)
	if err != nil {
		return Page[LogEntry]{}, fmt.Errorf("list app errors: %w", err)
	}

	c.logResponse(ctx, resp.HTTPResponse, resp.Body)

	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return pageOf[LogEntry](nil, nil), nil
		}
		return pageOf(&resp.JSON200.Data, resp.JSON200.NextCursor), nil
	case http.StatusBadRequest:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON400, http.StatusBadRequest)
	case http.StatusUnauthorized:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON401, http.StatusUnauthorized)
	case http.StatusNotFound:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON404, http.StatusNotFound)
	case http.StatusUnprocessableEntity:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON422, http.StatusUnprocessableEntity)
	case http.StatusTooManyRequests:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON429, http.StatusTooManyRequests)
	case http.StatusBadGateway:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON502, http.StatusBadGateway)
	case http.StatusServiceUnavailable:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON503, http.StatusServiceUnavailable)
	case http.StatusGatewayTimeout:
		return Page[LogEntry]{}, problemToError(resp.ApplicationproblemJSON504, http.StatusGatewayTimeout)
	default:
		return Page[LogEntry]{}, problemFromBody(resp.Body, resp.StatusCode())
	}
}

// NewCodeAppSource builds an appSource for a code-based create or update.
func NewCodeAppSource(src CodeSourceUpsert) (AppSourceUpsert, error) {
	var source gen.AppSourceUpsert_Source
	if err := source.FromCodeSourceUpsert(src); err != nil {
		return AppSourceUpsert{}, err
	}
	return AppSourceUpsert{
		Type:   AppSourceTypeCode,
		Source: source,
	}, nil
}

// NewContainerAppSource builds an appSource for a container-based create or update.
func NewContainerAppSource(src ContainerSource) (AppSourceUpsert, error) {
	var source gen.AppSourceUpsert_Source
	if err := source.FromContainerSource(src); err != nil {
		return AppSourceUpsert{}, err
	}
	return AppSourceUpsert{
		Type:   AppSourceTypeContainer,
		Source: source,
	}, nil
}
