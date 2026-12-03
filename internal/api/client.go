package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/schema"
)

// Client provides business-logic methods for the Runware API.
// It delegates wire-level communication to the injected Transport.
type Client struct {
	transport                transport.Transport
	logger                   *slog.Logger
	schemaBaseURLOverride    string // non-empty overrides the package-level schemaBaseURL constant
	unknownTaskWait          time.Duration
	now                      func() time.Time
	lostReplyNotFoundWait    time.Duration
	lostReplyUnreachableWait time.Duration
	lostReplyOutcomeWait     time.Duration
}

// unknownTaskWait is how long Poll accepts getResponse rows with no record of
// the task. A task the API received shows its own taskType within a second of
// its acknowledgment, while a taskUUID it never received, or a sync task
// getResponse does not follow, such as one that finished in its own request or
// one whose WebSocket dropped, gets a "getResponse" row in "processing" for as
// long as it is asked.
const unknownTaskWait = 30 * time.Second

// lostReplyNotFoundWait is how long reading a lost reply back accepts
// taskNotFound. getTaskDetails takes a few seconds to record a task, so a task
// still unknown after this most likely never arrived.
const lostReplyNotFoundWait = 30 * time.Second

// lostReplyUnreachableWait is how long reading a lost reply back retries reads
// that fail with a connection error in a row, which the failure that lost the
// reply can still cause.
const lostReplyUnreachableWait = 30 * time.Second

// lostReplyOutcomeWait is how long reading a lost reply back accepts replies
// that show neither the task running nor an outcome, such as an empty reply or
// a response with neither data nor errors, from the start of the read that
// brought the first of them, as for failing reads, until one shows the task
// running. Those may never change, unlike the record of a running task, which
// shows a null response until the task ends.
const lostReplyOutcomeWait = 30 * time.Second

// NewClient creates a Client backed by the given transport.
func NewClient(t transport.Transport, logger *slog.Logger) *Client {
	return &Client{
		transport:                t,
		logger:                   logger,
		unknownTaskWait:          unknownTaskWait,
		now:                      time.Now,
		lostReplyNotFoundWait:    lostReplyNotFoundWait,
		lostReplyUnreachableWait: lostReplyUnreachableWait,
		lostReplyOutcomeWait:     lostReplyOutcomeWait,
	}
}

// Ping checks API connectivity.
func (c *Client) Ping(ctx context.Context) (*PingResult, error) {
	tasks := []any{
		&PingRequest{
			TaskType: taskTypePing,
			TaskUUID: uuid.New(),
		},
	}

	data, err := c.transport.Send(ctx, tasks)
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		return nil, fmt.Errorf("empty response from ping")
	}

	var result PingResult
	if err := json.Unmarshal(data[0], &result); err != nil {
		return nil, fmt.Errorf("failed to parse ping response: %w", err)
	}

	return &result, nil
}

// AccountDetails fetches account information.
func (c *Client) AccountDetails(ctx context.Context) (*AccountResult, error) {
	tasks := []any{
		&AccountManagementRequest{
			TaskType:  taskTypeAccountManagement,
			TaskUUID:  uuid.New(),
			Operation: "getDetails",
		},
	}

	data, err := c.transport.Send(ctx, tasks)
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		return nil, fmt.Errorf("empty response from account details")
	}

	var result AccountResult
	if err := json.Unmarshal(data[0], &result); err != nil {
		return nil, fmt.Errorf("failed to parse account response: %w", err)
	}

	return &result, nil
}

// UploadImage uploads an image to the Runware platform via the imageUpload task
// and returns the stored asset's UUID. image may be a publicly accessible URL, a
// data URI, or a base64-encoded image, per the API contract.
//
// Superseded by MediaStorage, which handles any media type and supports deletion;
// retained for the deprecated "upload" command.
func (c *Client) UploadImage(ctx context.Context, image string) (*ImageUploadResult, error) {
	if image == "" {
		return nil, fmt.Errorf("image is required")
	}

	tasks := []any{
		&ImageUploadRequest{
			TaskType: taskTypeImageUpload,
			TaskUUID: uuid.New(),
			Image:    image,
		},
	}

	data, err := c.transport.Send(ctx, tasks)
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		return nil, fmt.Errorf("empty response from imageUpload")
	}

	var result ImageUploadResult
	if err := json.Unmarshal(data[0], &result); err != nil {
		return nil, fmt.Errorf("failed to parse imageUpload response: %w", err)
	}

	return &result, nil
}

// MediaStorage stores or removes media via the mediaStorage task. operation is
// "upload" or "delete"; media is the asset (publicly accessible URL, data URI, or
// base64 string) for upload, or the mediaUUID to remove for delete. Upload returns
// the stored asset's MediaUUID and MediaURL; delete returns just the MediaUUID.
func (c *Client) MediaStorage(ctx context.Context, operation, media string) (*MediaStorageResult, error) {
	if operation == "" {
		return nil, fmt.Errorf("operation is required")
	}
	if media == "" {
		return nil, fmt.Errorf("media is required")
	}

	tasks := []any{
		&MediaStorageRequest{
			TaskType:  taskTypeMediaStorage,
			TaskUUID:  uuid.New(),
			Operation: operation,
			Media:     media,
		},
	}

	data, err := c.transport.Send(ctx, tasks)
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		return nil, fmt.Errorf("empty response from mediaStorage")
	}

	var result MediaStorageResult
	if err := json.Unmarshal(data[0], &result); err != nil {
		return nil, fmt.Errorf("failed to parse mediaStorage response: %w", err)
	}

	return &result, nil
}

// submit sends a single arbitrary task payload and returns all raw JSON responses.
// It is the low-level wire call used by Run after system fields have been injected.
func (c *Client) submit(ctx context.Context, payload map[string]any) ([]json.RawMessage, error) {
	data, err := c.transport.Send(ctx, []any{payload})
	if err != nil {
		return nil, err
	}
	return data, nil
}

// Run executes the full inference lifecycle for the given model.
//
// model is the AIR identifier of the model to run (e.g. "runware:101@1").
// args is a slice of key=value strings (e.g. ["positivePrompt=hello", "width=1024"]).
// They are parsed against the model's fetched JSON Schema so that type coercion
// (string vs number vs bool) is schema-driven rather than best-effort.
// System fields (taskType) are injected automatically; callers must not include it in args.
// deliveryMethod may be set via --delivery-method or a key=value argument.
// taskUUID is optional: supply it to use a specific identifier, or omit it to have one generated.
//
// For async delivery Run polls until a success result is received or the context
// is canceled. For sync delivery the submit response is returned directly, unless
// the task was still processing when the server stopped waiting, in which case
// the API continues it as async and Run polls for it the same way. Unlike Poll,
// Run never fails a task for getResponse having no record of it: its submission
// already showed that the API received it. A sync task whose reply was lost is
// read back with getTaskDetails when that can work (see canReadBack), and what
// that brings is handled as the reply would have been. One that cannot be read
// back, or whose read-back ends without its outcome, fails with an error that
// says whether runware result can still collect it.
func (c *Client) Run(ctx context.Context, model string, args []string, opts RunOptions) ([]json.RawMessage, error) {
	if model == "" {
		return nil, ErrModelRequired
	}

	baseURL := c.schemaBaseURLOverride
	if baseURL == "" {
		baseURL = schemaBaseURL
	}

	// Fetch the model schema; fail-open when the caller has supplied a task type.
	var modelSchema *ModelSchema
	ms, err := fetchModelSchema(ctx, model, schemaClient, baseURL)
	if err != nil {
		if opts.TaskType == "" {
			return nil, fmt.Errorf("could not fetch schema for %q: %w; set --task-type to skip validation", model, err)
		}
		c.logger.Warn("schema unavailable; skipping validation", "model", model, "err", err)
	} else {
		modelSchema = ms
	}

	// Unmarshal the request schema node for validation and field extraction.
	var reqSchema schema.Node
	if modelSchema != nil {
		if err := json.Unmarshal(modelSchema.RequestSchema, &reqSchema); err != nil {
			return nil, fmt.Errorf("failed to parse request schema: %w", err)
		}
	}

	// Determine the task type: caller override > schema detection.
	taskType := opts.TaskType
	if taskType == "" {
		detected, ok := schema.ExtractTaskType(reqSchema)
		if !ok {
			return nil, fmt.Errorf("could not detect task type for model %q; set --task-type", model)
		}
		taskType = detected
	}

	// modelUpload is a platform utility, not an inference task; it has its own
	// command with explicit flags.
	if taskType == string(taskTypeModelUpload) {
		return nil, ErrModelUploadViaRun
	}

	// Parse args against the real schema so type coercion is schema-driven.
	// Protected fields are rejected here.
	payload := make(map[string]any, len(args)+4)
	payload[fieldModel] = model
	for _, a := range args {
		path, v, err := schema.ParseKV(a, reqSchema)
		if err != nil {
			return nil, fmt.Errorf("invalid argument %q: %w", a, err)
		}
		if hint, blocked := schema.IsProtected(path[0]); blocked {
			return nil, fmt.Errorf("argument %q: key %q is reserved — %s", a, path[0], hint)
		}
		schema.DeepSet(payload, path, v)
	}

	// Validate required fields and conditional constraints — opt-in via --validate.
	// Off by default so the API remains the source of truth for requirements; the
	// fetched schema can disagree with the live API.
	if modelSchema != nil && opts.Validate {
		if err := schema.ValidateRequired(reqSchema, payload); err != nil {
			return nil, err
		}
		if err := schema.ValidateAllOf(reqSchema, payload); err != nil {
			return nil, err
		}
		if dm := schema.ResolveDeliveryMethod(opts.DeliveryMethod, payload, reqSchema); dm != "" {
			payload[fieldDeliveryMethod] = dm
		}
		if err := schema.ValidateEnums(reqSchema, payload); err != nil {
			return nil, err
		}
		if err := schema.ValidateConstraints(reqSchema, payload); err != nil {
			return nil, err
		}
	}

	// Resolve delivery method: payload value > opts override > schema default.
	deliveryMethod := schema.ResolveDeliveryMethod(opts.DeliveryMethod, payload, reqSchema)
	if deliveryMethod != "" {
		payload[fieldDeliveryMethod] = deliveryMethod
	}
	if opts.NoWait {
		if deliveryMethod != string(DeliveryMethodAsync) {
			return nil, ErrNoWaitSync
		}
		// The --delivery-method default is async, so a schema that offers no
		// async delivery would otherwise be sent one.
		if options, _ := schema.ExtractDeliveryMethod(reqSchema); len(options) > 0 && !slices.Contains(options, string(DeliveryMethodAsync)) {
			return nil, ErrNoWaitNoAsync
		}
	}

	// Inject system fields. Use a caller-supplied taskUUID if provided, otherwise generate.
	var taskUUID uuid.UUID
	if raw, ok := payload[fieldTaskUUID]; ok {
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("taskUUID: expected string UUID, got %T", raw)
		}
		parsed, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("taskUUID: invalid UUID %q: %w", s, err)
		}
		taskUUID = parsed
	} else {
		taskUUID = uuid.New()
	}
	payload[fieldTaskType] = taskType
	payload[fieldTaskUUID] = taskUUID

	// Submit the request to the API.
	initialResults, err := c.submit(ctx, payload)
	if err != nil {
		if _, lost := errors.AsType[*transport.ConnectionLostError](err); lost {
			if deliveryMethod == string(DeliveryMethodAsync) {
				return nil, fmt.Errorf("%w. If it was, wait for it with: runware result %s", err, taskUUID)
			}
			if canReadBack(taskType, payload) {
				// What it reads back goes on as a reply that came back would,
				// so an item still processing is polled for.
				initialResults, err = c.readLostReply(ctx, taskUUID, opts.PollInterval, err)
			} else {
				err = c.lostSyncReply(err, taskUUID)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	submitted := Submission{
		TaskUUID: taskUUID,
		TaskType: taskType,
	}
	if opts.NoWait {
		if opts.OnSubmit != nil {
			opts.OnSubmit(submitted)
		}
		return initialResults, nil
	}

	// For async delivery, discard the submit acknowledgment and poll until done.
	if deliveryMethod == string(DeliveryMethodAsync) || hasProcessingItem(initialResults) {
		if opts.OnSubmit != nil {
			opts.OnSubmit(submitted)
		}
		minResults := max(extractInt(payload, "numberResults"), 1)
		return c.poll(ctx, taskUUID, opts.PollInterval, minResults, opts.OnProgress, false)
	}

	return initialResults, nil
}

// detailsTaskTypes are the task types the API records for getTaskDetails. Any
// other type answers taskNotFound.
var detailsTaskTypes = map[string]struct{}{
	"imageInference":         {},
	"3dInference":            {},
	"imageCaption":           {},
	"videoCaption":           {},
	"caption":                {},
	"audioTranscription":     {},
	"promptEnhance":          {},
	"imageUpscale":           {},
	"upscale":                {},
	"imageBackgroundRemoval": {},
	"removeBackground":       {},
	"imageMasking":           {},
	"photoMaker":             {},
	"videoInference":         {},
	"audioInference":         {},
	"textInference":          {},
	"vectorize":              {},
	"training":               {},
	"tools":                  {},
}

// canReadBack reports whether a sync task whose reply was lost can be read back
// with getTaskDetails: its type must be recorded, and it must have one result,
// since getTaskDetails returns only one result of a task that has several.
// promptEnhance counts its results in promptVersions.
func canReadBack(taskType string, payload map[string]any) bool {
	_, recorded := detailsTaskTypes[taskType]
	return recorded && extractInt(payload, "numberResults") <= 1 && extractInt(payload, "promptVersions") <= 1
}

// retryableRead reports whether a failed getTaskDetails read is worth another
// within lostReplyUnreachableWait: the connection failed or the read timed out
// (its context.DeadlineExceeded is a net.Error), the API answered with an error
// it marks retryable, such as a rate limit or a server error, or a gateway
// answered with a 5xx page. These are most likely in the outage that lost the
// reply.
func retryableRead(err error) bool {
	if transport.IsConnectionError(err) {
		return true
	}
	if re, ok := errors.AsType[*transport.RunwareError](err); ok {
		return re.Retryable
	}
	if bad, ok := errors.AsType[*transport.UnreadableReplyError](err); ok {
		return bad.StatusCode >= http.StatusInternalServerError
	}
	return false
}

// readLostReply reads the result of a sync task whose reply was lost with
// getTaskDetails, every interval, until it is there or the context ends. It
// reads on while the task is recorded as running, however long it runs, as
// Poll does with a task that is processing. It waits through taskNotFound for
// lostReplyNotFoundWait from the start, through reads that fail in a way
// retryableRead accepts for lostReplyUnreachableWait in a row, which also
// bounds each read, and through replies that show neither a running task nor
// an outcome for lostReplyOutcomeWait from the first of them, until one shows
// the task running. A task that failed comes back with its own error, also
// when it is recorded in the nested form getTaskDetails has used. An item or a
// response it cannot decode, any other failed read, or a wait that runs out
// gives up with lost, which names the task, and says whether runware result
// can still collect it. Stopped by the caller, it says the same.
func (c *Client) readLostReply(ctx context.Context, taskID uuid.UUID, interval time.Duration, lost error) ([]json.RawMessage, error) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	c.logger.Info("reply lost, reading the result back with getTaskDetails", "taskUUID", taskID)
	gaveUp := c.lostSyncReply(lost, taskID)
	stopped := func() error {
		return &readBackStoppedError{
			lost:     lost,
			cause:    ctx.Err(),
			taskUUID: taskID,
			overHTTP: gaveUp.overHTTP,
		}
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	start := time.Now()
	var unreachableSince, noOutcomeSince time.Time

	for {
		select {
		case <-ctx.Done():
			return nil, stopped()
		case <-ticker.C:
		}

		// A read can wait on a reconnect or a timeout far longer than the wait
		// for reads that fail, so it gets what is left of that wait, and none is
		// sent once the wait is spent.
		readStart := time.Now()
		budget := c.lostReplyUnreachableWait
		if !unreachableSince.IsZero() {
			budget -= time.Since(unreachableSince)
		}
		if budget <= 0 {
			return nil, gaveUp
		}
		readCtx, cancelRead := context.WithTimeout(ctx, budget)
		data, err := c.transport.Send(readCtx, []any{
			&GetTaskDetailsRequest{
				TaskType: taskTypeGetTaskDetails,
				TaskUUID: taskID,
			},
		})
		cancelRead()
		if err != nil {
			if ctx.Err() != nil {
				return nil, stopped()
			}
			re, ok := errors.AsType[*transport.RunwareError](err)
			if ok && re.RawCode == "taskNotFound" && time.Since(start) < c.lostReplyNotFoundWait {
				// The API answered, so the connection is back.
				unreachableSince = time.Time{}
				continue
			}
			if retryableRead(err) {
				if unreachableSince.IsZero() {
					unreachableSince = readStart
				}
				if time.Since(unreachableSince) < c.lostReplyUnreachableWait {
					continue
				}
			}
			return nil, gaveUp
		}
		unreachableSince = time.Time{}

		if len(data) > 0 {
			var details *taskDetailsItem
			if err := json.Unmarshal(data[0], &details); err != nil || details == nil {
				return nil, gaveUp
			}
			if string(details.Response) == "null" {
				noOutcomeSince = time.Time{}
				continue
			}
			var outcome taskDetailsResponse
			if len(details.Response) > 0 {
				if err := json.Unmarshal(details.Response, &outcome); err != nil {
					return nil, gaveUp
				}
			}
			if len(outcome.Errors) > 0 {
				return nil, namingTask(&outcome.Errors[0], taskID)
			}
			if len(outcome.Data) > 0 {
				return outcome.Data, nil
			}
			if failure := outcome.nestedFailure(taskID); failure != nil {
				return nil, failure
			}
		}
		if noOutcomeSince.IsZero() {
			noOutcomeSince = readStart
		}
		if time.Since(noOutcomeSince) >= c.lostReplyOutcomeWait {
			return nil, gaveUp
		}
	}
}

// lostSyncReply is lost, the error of a sync task whose reply was lost, with
// whether runware result can still collect the task, which depends on the
// transport it was sent over.
func (c *Client) lostSyncReply(lost error, taskID uuid.UUID) *lostSyncReplyError {
	_, overHTTP := c.transport.(*transport.HTTPTransport)
	return &lostSyncReplyError{
		lost:     lost,
		taskUUID: taskID,
		overHTTP: overHTTP,
	}
}

func hasProcessingItem(items []json.RawMessage) bool {
	for _, raw := range items {
		var item pollResponseItem
		if err := json.Unmarshal(raw, &item); err != nil {
			continue
		}
		if item.Status == "processing" {
			return true
		}
	}
	return false
}

// ModelSearch searches for models on the Runware platform.
func (c *Client) ModelSearch(ctx context.Context, req ModelSearchRequest) (*ModelSearchResponse, error) {
	req.TaskType = taskTypeModelSearch
	req.TaskUUID = uuid.New()

	data, err := c.transport.Send(ctx, []any{req})
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		return nil, fmt.Errorf("empty response from modelSearch")
	}

	var result ModelSearchResponse
	if err := json.Unmarshal(data[0], &result); err != nil {
		return nil, fmt.Errorf("failed to parse modelSearch response: %w", err)
	}

	return &result, nil
}

// modelUpload pipeline terminal statuses.
const (
	uploadStatusReady  = "ready"
	uploadStatusFailed = "failed"
)

// ModelUpload submits a modelUpload task and follows the streamed pipeline
// statuses (validated → downloaded → optimized → stored) until the model is
// ready or the upload fails.
//
// The pipeline statuses are only delivered as streamed frames over the
// WebSocket transport (the API does not expose them via getResponse polling),
// so the transport must implement [transport.StreamSender].
func (c *Client) ModelUpload(ctx context.Context, req ModelUploadRequest, opts ModelUploadOptions) (*ModelUploadResult, error) {
	ss, ok := c.transport.(transport.StreamSender)
	if !ok {
		return nil, ErrModelUploadTransport
	}

	req.TaskType = taskTypeModelUpload
	req.TaskUUID = uuid.New()

	var result *ModelUploadResult
	var lastStatus string
	err := ss.SendStream(ctx, req, func(raw json.RawMessage) (bool, error) {
		res, done, err := consumeUploadFrame(raw, opts.OnStatus, &lastStatus)
		if done {
			result = res
		}
		return done, err
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("model upload stream ended without a terminal status")
	}
	return result, nil
}

// consumeUploadFrame inspects a single modelUpload pipeline frame. done is
// true for a terminal frame ("ready", "failed", or other error statuses such as
// "error downloading"). Intermediate statuses are reported through onStatus,
// deduplicated against *lastStatus so repeated frames for the same phase fire
// the callback once.
func consumeUploadFrame(raw json.RawMessage, onStatus func(status, message string), lastStatus *string) (*ModelUploadResult, bool, error) {
	var item ModelUploadResult
	if err := json.Unmarshal(raw, &item); err != nil {
		// Unparseable frames are skipped, not fatal: the stream continues
		// until a terminal frame arrives.
		return nil, false, nil //nolint:nilerr
	}
	switch item.Status {
	case uploadStatusReady:
		return &item, true, nil
	case "":
		return nil, false, nil
	default:
		if msg, failed := uploadFailureMessage(item.Status, item.Message); failed {
			return nil, true, fmt.Errorf("model upload failed: %s", msg)
		}
		if item.Status != *lastStatus {
			*lastStatus = item.Status
			if onStatus != nil {
				onStatus(item.Status, item.Message)
			}
		}
		return nil, false, nil
	}
}

// uploadFailureMessage reports whether a modelUpload pipeline status is terminal
// failure and returns the message to surface to the caller.
func uploadFailureMessage(status, message string) (string, bool) {
	if status == uploadStatusFailed || strings.Contains(strings.ToLower(status), "error") {
		if message != "" {
			return message, true
		}
		if status == uploadStatusFailed {
			return "no failure reason reported", true
		}
		return status, true
	}
	return "", false
}

// Poll polls for async task results using the getResponse task type.
// It blocks until a single poll cycle returns as many items with status
// "success" as minResults and as the rows it lists, a data item reports status
// "error", the context is canceled, or a fatal API/auth error occurs.
// getResponse lists a row per result from the start, so a task polled without
// its numberResults still waits for every result. minResults < 1 is treated
// as 1. When getResponse answers for unknownTaskWait in a row with rows that
// all have no record of the task, it fails with a TaskNotFoundError.
//
// onProgress is called with the reported progress percentage (0–100) each time
// a "processing" status item is received. It may be nil.
func (c *Client) Poll(ctx context.Context, taskID uuid.UUID, interval time.Duration, minResults int, onProgress func(int)) ([]json.RawMessage, error) {
	return c.poll(ctx, taskID, interval, minResults, onProgress, true)
}

// poll is Poll, failing a task getResponse has no record of only when
// failUnknown is set.
func (c *Client) poll(ctx context.Context, taskID uuid.UUID, interval time.Duration, minResults int, onProgress func(int), failUnknown bool) ([]json.RawMessage, error) {
	if minResults < 1 {
		minResults = 1
	}
	if interval == 0 {
		interval = 2 * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var unknownSince time.Time

	for {
		tasks := []any{
			&GetResponseRequest{
				TaskType: taskTypeGetResponse,
				TaskUUID: taskID,
			},
		}

		data, err := c.transport.Send(ctx, tasks)
		if err != nil {
			var re *transport.RunwareError
			if errors.As(err, &re) || transport.IsAuthError(err) {
				return nil, err
			}
			if c.logger.Enabled(ctx, slog.LevelDebug) {
				c.logger.Debug("poll error", "err", err)
			}
			// A failed send is no answer, so the answers with no record of the
			// task start over, as after an empty reply.
			unknownSince = time.Time{}
		} else {
			// Evaluate each poll cycle independently: the server re-sends all
			// completed results on every getResponse call, so accumulating across
			// cycles would produce duplicates. We wait until one cycle returns
			// a success item for minResults and for every row it lists, or keep
			// retrying while the task is processing. A row that cannot finish,
			// with a status other than success or processing, or one that has no
			// record of the task, is not waited for.
			var cycleResults []json.RawMessage
			known := false
			listed := len(data)
			for _, raw := range data {
				var item pollResponseItem
				if err := json.Unmarshal(raw, &item); err != nil {
					// A row this client cannot read is no proof the API lacks the task.
					known = true
					continue
				}
				if item.TaskType != string(taskTypeGetResponse) {
					known = true
				}
				if item.TaskType == string(taskTypeGetResponse) || (item.Status != "success" && item.Status != "processing") {
					listed--
				}
				switch item.Status {
				case "success":
					cycleResults = append(cycleResults, raw)
				case "processing":
					if onProgress != nil {
						onProgress(item.Progress)
					}
				case "error":
					return nil, pollTerminalError(item)
				}
			}
			if len(cycleResults) >= max(minResults, listed) {
				return cycleResults, nil
			}
			if failUnknown {
				switch {
				case known || len(data) == 0:
					unknownSince = time.Time{}
				case unknownSince.IsZero():
					unknownSince = c.now()
				case c.now().Sub(unknownSince) >= c.unknownTaskWait:
					return nil, &TaskNotFoundError{
						TaskUUID: taskID,
						Waited:   c.now().Sub(unknownSince),
					}
				}
			}
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// pollTerminalError formats a terminal poll failure from a getResponse data item.
func pollTerminalError(item pollResponseItem) error {
	if item.Message != "" {
		if item.Code != "" {
			return fmt.Errorf("task failed (%s): %s", item.Code, item.Message)
		}
		return fmt.Errorf("task failed: %s", item.Message)
	}
	if item.Code != "" {
		return fmt.Errorf("task failed (%s)", item.Code)
	}
	return fmt.Errorf("task failed with status %q", item.Status)
}

// extractInt returns the value stored at key in m as an int.
// It handles both int64 (schema-coerced integer) and float64 (bestEffortDecode
// fallback). Returns 0 when the key is absent or the value is not a number.
func extractInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}
