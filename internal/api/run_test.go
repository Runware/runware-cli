package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
)

// testModelAIR is a placeholder AIR identifier used across Client.Run tests.
const testModelAIR = "test:model@1"

const fieldSeed = "seed"

// inferenceSchemaServer starts an httptest.Server that returns the given
// requestSchema JSON for any request. The returned URL (with trailing slash) is
// suitable for use as Client.schemaBaseURLOverride in tests.
func inferenceSchemaServer(t *testing.T, requestSchema any) *httptest.Server {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"requestSchema":  requestSchema,
		"responseSchema": map[string]any{},
		"documentation":  "",
	})
	if err != nil {
		t.Fatalf("inferenceSchemaServer: marshal: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// requestSchemaWithTaskType returns a minimal request schema whose taskType
// property has a const value, and whose deliveryMethod property has the given
// default (empty string means the property is omitted entirely).
func requestSchemaWithTaskType(taskType, deliveryMethodDefault string) map[string]any {
	props := map[string]any{
		fieldTaskType: map[string]any{
			"const": taskType,
		},
	}
	if deliveryMethodDefault != "" {
		props["deliveryMethod"] = map[string]any{
			"default": deliveryMethodDefault,
		}
	}
	return map[string]any{
		"properties": props,
	}
}

// TestClientRun_SyncSuccess: schema auto-detects taskType and sync delivery;
// the submit response is returned directly without polling.
func TestClientRun_SyncSuccess(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	expected := successItem(t, map[string]any{"imageURL": "https://example.com/img.png"})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{expected}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	results, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	// Only one transport call: the submit — no poll.
	if mock.callCount != 1 {
		t.Errorf("expected 1 transport call (submit only), got %d", mock.callCount)
	}
}

// TestClientRun_AsyncSuccess: schema auto-detects taskType and async delivery;
// submit is called once, then Poll is called until a success item is received.
func TestClientRun_AsyncSuccess(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("videoInference", "async"))

	submitAck := rawJSON(t, map[string]any{fieldTaskUUID: "some-uuid"})
	pollResult := successItem(t, map[string]any{"videoURL": "https://example.com/vid.mp4"})

	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{submitAck}},  // submit
			{data: []json.RawMessage{pollResult}}, // first poll → success
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	results, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	// Two transport calls: submit + one poll.
	if mock.callCount != 2 {
		t.Errorf("expected 2 transport calls (submit + poll), got %d", mock.callCount)
	}
}

// TestClientRun_SchemaUnavailable_TaskTypeProvided: schema endpoint returns 404;
// because TaskType is provided in RunOptions the call proceeds without validation.
func TestClientRun_SchemaUnavailable_TaskTypeProvided(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	expected := successItem(t, map[string]any{"audioURL": "https://example.com/aud.mp3"})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{expected}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	results, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		TaskType: "audioInference",
	})
	if err != nil {
		t.Fatalf("unexpected error when schema unavailable but TaskType provided: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// TestClientRun_SchemaUnavailable_NoTaskType: schema endpoint returns 404 and no
// task type is provided; Run must return a descriptive error.
func TestClientRun_SchemaUnavailable_NoTaskType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	c := NewClient(&mockTransport{}, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{})
	if err == nil {
		t.Fatal("expected error when schema unavailable and no TaskType, got nil")
	}
	if !strings.Contains(err.Error(), "--task-type") {
		t.Errorf("expected error to mention --task-type, got: %v", err)
	}
}

// TestClientRun_ModelUploadRejected_TaskTypeOption: passing modelUpload via
// RunOptions.TaskType must be rejected with a redirect to 'model upload'
// before any transport call is made.
func TestClientRun_ModelUploadRejected_TaskTypeOption(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	mock := &mockTransport{}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		TaskType: "modelUpload",
	})
	if !errors.Is(err, ErrModelUploadViaRun) {
		t.Fatalf("expected ErrModelUploadViaRun, got: %v", err)
	}
	if mock.callCount != 0 {
		t.Errorf("expected 0 transport calls, got %d", mock.callCount)
	}
}

// TestClientRun_ModelUploadRejected_SchemaDetected: a schema that resolves to
// taskType modelUpload must also be rejected with the redirect error.
func TestClientRun_ModelUploadRejected_SchemaDetected(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("modelUpload", ""))

	mock := &mockTransport{}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{})
	if !errors.Is(err, ErrModelUploadViaRun) {
		t.Fatalf("expected ErrModelUploadViaRun, got: %v", err)
	}
	if mock.callCount != 0 {
		t.Errorf("expected 0 transport calls, got %d", mock.callCount)
	}
}

// TestClientRun_ValidationFailure: schema declares a required field that is absent
// from params; with Validate enabled, Run must return a validation error before
// submitting.
func TestClientRun_ValidationFailure(t *testing.T) {
	schema := requestSchemaWithTaskType("imageInference", "sync")
	schema["required"] = []string{"positivePrompt"}
	srv := inferenceSchemaServer(t, schema)

	mock := &mockTransport{}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{Validate: true})
	if err == nil {
		t.Fatal("expected validation error for missing required field, got nil")
	}
	if !strings.Contains(err.Error(), "positivePrompt") {
		t.Errorf("expected error to mention positivePrompt, got: %v", err)
	}
	// No transport calls should have been made — error must surface before submit.
	if mock.callCount != 0 {
		t.Errorf("expected 0 transport calls before validation error, got %d", mock.callCount)
	}
}

// TestClientRun_ValidationOptIn_OffByDefault: the same missing-required-field
// input is submitted (not rejected client-side) when Validate is off, so the API
// is the source of truth for requirements (RUN-10584).
func TestClientRun_ValidationOptIn_OffByDefault(t *testing.T) {
	schema := requestSchemaWithTaskType("imageInference", "sync")
	schema["required"] = []string{"positivePrompt"}
	srv := inferenceSchemaServer(t, schema)

	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{successItem(t, nil)}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{})
	if err != nil {
		t.Fatalf("unexpected client-side validation error with Validate off: %v", err)
	}
	if mock.callCount != 1 {
		t.Errorf("expected request to be submitted (1 transport call), got %d", mock.callCount)
	}
}

// TestClientRun_OnProgressCalled: async delivery; OnProgress receives each
// progress value reported by the poll loop before the success item arrives.
func TestClientRun_OnProgressCalled(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("videoInference", "async"))

	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{rawJSON(t, map[string]any{fieldTaskUUID: "x"})}}, // submit
			{data: []json.RawMessage{processingItem(t, 30)}},
			{data: []json.RawMessage{processingItem(t, 70)}},
			{data: []json.RawMessage{successItem(t, nil)}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	var got []int
	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
		OnProgress: func(p int) {
			got = append(got, p)
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fmt.Sprint(got) != "[30 70]" {
		t.Errorf("expected progress [30 70], got %v", got)
	}
}

// TestClientRun_RawArgs_SchemaCoercesStringField: when the schema declares a
// field as type string, passing it as "field=true" must produce the string
// "true" in the submitted payload, not the boolean true.
func TestClientRun_RawArgs_SchemaCoercesStringField(t *testing.T) {
	requestSchema := map[string]any{
		"properties": map[string]any{
			fieldTaskType: map[string]any{
				"const": "imageInference",
			},
			"deliveryMethod": map[string]any{
				"default": "sync",
			},
			"someStringField": map[string]any{
				"type": "string",
			},
		},
	}
	srv := inferenceSchemaServer(t, requestSchema)

	expected := successItem(t, nil)
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{expected}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, []string{"someStringField=true"}, RunOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Inspect what was actually submitted.
	if len(mock.captured) == 0 {
		t.Fatal("no transport calls captured")
	}
	tasks := mock.captured[0]
	if len(tasks) == 0 {
		t.Fatal("submitted tasks slice is empty")
	}
	taskBytes, err := json.Marshal(tasks[0])
	if err != nil {
		t.Fatalf("marshal captured task: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(taskBytes, &payload); err != nil {
		t.Fatalf("unmarshal captured task: %v", err)
	}

	v, ok := payload["someStringField"]
	if !ok {
		t.Fatal("someStringField not present in submitted payload")
	}
	// Schema says string; value must be the string "true", not bool true.
	if s, isString := v.(string); !isString || s != "true" {
		t.Errorf("expected someStringField to be string %q, got %T(%v)", "true", v, v)
	}
}

// TestClientRun_RawArgs_ProtectedFieldRejected: passing a reserved field name
// (e.g. taskType) must return an error before any transport call is made.
func TestClientRun_RawArgs_ProtectedFieldRejected(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	mock := &mockTransport{}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, []string{"taskType=overridden"}, RunOptions{})
	if err == nil {
		t.Fatal("expected error for protected field taskType, got nil")
	}
	if !strings.Contains(err.Error(), "reserved") {
		t.Errorf("expected error to mention %q, got: %v", "reserved", err)
	}
	// No transport calls: error must surface before submit.
	if mock.callCount != 0 {
		t.Errorf("expected 0 transport calls, got %d", mock.callCount)
	}
}

// TestClientRun_RawArgs_InvalidKV: an argument without an equals sign must return
// a parse error before any transport call is made.
func TestClientRun_RawArgs_InvalidKV(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	mock := &mockTransport{}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, []string{"noequalssign"}, RunOptions{})
	if err == nil {
		t.Fatal("expected parse error for invalid key=value arg, got nil")
	}
	if !strings.Contains(err.Error(), "noequalssign") {
		t.Errorf("expected error to mention the bad argument, got: %v", err)
	}
	// No transport calls: error must surface before submit.
	if mock.callCount != 0 {
		t.Errorf("expected 0 transport calls, got %d", mock.callCount)
	}
}

// TestClientRun_UserProvidedTaskUUID: a caller-supplied taskUUID must be accepted and used
// (after UUID validation) instead of being overwritten with a new UUID.
func TestClientRun_UserProvidedTaskUUID(t *testing.T) {
	const wantUUID = "d58cbacc-bed6-413e-9e4a-b118e4d84035"

	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{successItem(t, nil)}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, []string{"taskUUID=" + wantUUID}, RunOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mock.captured) == 0 {
		t.Fatal("no transport calls captured")
	}
	tasks := mock.captured[0]
	if len(tasks) == 0 {
		t.Fatal("submitted tasks slice is empty")
	}
	taskBytes, err := json.Marshal(tasks[0])
	if err != nil {
		t.Fatalf("marshal captured task: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(taskBytes, &payload); err != nil {
		t.Fatalf("unmarshal captured task: %v", err)
	}
	got, ok := payload[fieldTaskUUID]
	if !ok {
		t.Fatal("taskUUID not present in submitted payload")
	}
	if s, _ := got.(string); s != wantUUID {
		t.Errorf("taskUUID: got %q, want %q", s, wantUUID)
	}
}

// TestClientRun_UserProvidedTaskUUID_Invalid: an invalid UUID value must return
// an error before any transport call is made.
func TestClientRun_UserProvidedTaskUUID_Invalid(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	mock := &mockTransport{}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, []string{"taskUUID=not-a-uuid"}, RunOptions{})
	if err == nil {
		t.Fatal("expected error for invalid taskUUID, got nil")
	}
	if !strings.Contains(err.Error(), fieldTaskUUID) {
		t.Errorf("expected error to mention %q, got: %v", fieldTaskUUID, err)
	}
	if mock.callCount != 0 {
		t.Errorf("expected 0 transport calls, got %d", mock.callCount)
	}
}

func TestClientRun_SyncRowsWithoutStatusAreReturnedDirectly(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	row := rawJSON(t, map[string]any{
		fieldSeed: 7,
	})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{row}},
			{data: []json.RawMessage{successItem(t, map[string]any{fieldSeed: 8})}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	results, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 || string(results[0]) != string(row) {
		t.Fatalf("expected the sync row, got %s", results)
	}
	if mock.callCount != 1 {
		t.Errorf("expected 1 transport call (submit only), got %d", mock.callCount)
	}
}

func TestClientRun_SyncHandedOffPollsForResult(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	pollResult := successItem(t, map[string]any{"imageURL": "https://example.com/img.png"})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{processingItem(t, 0)}},
			{data: []json.RawMessage{processingItem(t, 0)}},
			{data: []json.RawMessage{pollResult}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	var submitted uuid.UUID
	results, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
		OnSubmit: func(taskUUID uuid.UUID) {
			submitted = taskUUID
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 || string(results[0]) != string(pollResult) {
		t.Fatalf("expected the polled result, got %s", results)
	}
	if mock.callCount != 3 {
		t.Errorf("expected 3 transport calls (submit + 2 polls), got %d", mock.callCount)
	}
	poll, ok := mock.captured[1][0].(*GetResponseRequest)
	if !ok {
		t.Fatalf("expected a getResponse poll, got %T", mock.captured[1][0])
	}
	if submitted == uuid.Nil || poll.TaskUUID != submitted {
		t.Errorf("expected the poll for the submitted task %s, got %s", submitted, poll.TaskUUID)
	}
}

func TestClientRun_SyncHandedOffReturnsEveryResultOnce(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	early := rawJSON(t, map[string]any{
		fieldSeed:  1,
		"imageURL": "https://example.com/one.png",
	})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{early, processingItem(t, 0)}},
			{data: []json.RawMessage{
				successItem(t, map[string]any{fieldSeed: 1}),
				successItem(t, map[string]any{fieldSeed: 2}),
			}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	results, err := c.Run(context.Background(), testModelAIR, []string{"numberResults=2"}, RunOptions{
		PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if mock.callCount != 2 {
		t.Errorf("expected 2 transport calls (submit + poll), got %d", mock.callCount)
	}
}

func TestClientRun_SyncHandedOffTaskFails(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))

	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{processingItem(t, 0)}},
			{data: []json.RawMessage{errorItem(t, "timeoutProvider", "The provider did not respond")}},
		},
	}

	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "did not respond") {
		t.Fatalf("expected the task's error, got %v", err)
	}
}

// submittedTaskUUID returns the taskUUID Run sent in its first transport call.
func submittedTaskUUID(t *testing.T, mock *mockTransport) string {
	t.Helper()
	payload, ok := mock.captured[0][0].(map[string]any)
	if !ok {
		t.Fatalf("submitted task is %T, want map[string]any", mock.captured[0][0])
	}
	return fmt.Sprint(payload[fieldTaskUUID])
}

// TestClientRun_AsyncSubmitLostNamesResult: an async submission whose
// acknowledgment was lost to a dropped connection may have been received, so
// the error says how to wait for it.
func TestClientRun_AsyncSubmitLostNamesResult(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("videoInference", "async"))
	lost := &transport.ConnectionLostError{
		TaskUUID: "lost",
		TaskType: "videoInference",
	}
	mock := &mockTransport{
		responses: []mockResponse{
			{err: lost},
		},
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{})

	if !errors.Is(err, lost) {
		t.Fatalf("expected the ConnectionLostError, got %v", err)
	}
	want := "runware result " + submittedTaskUUID(t, mock)
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not say %q", err, want)
	}
}

// TestClientRun_SyncSubmitLostHasNoResultHint: a sync task cannot be read back
// with runware result, so its error does not point there. The type is one
// getTaskDetails does not record, so the error comes back as it is.
func TestClientRun_SyncSubmitLostHasNoResultHint(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("controlNetPreprocess", "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: "lost",
		TaskType: "controlNetPreprocess",
	}
	mock := &mockTransport{
		responses: []mockResponse{
			{err: lost},
		},
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{})

	if !errors.Is(err, lost) {
		t.Fatalf("expected the ConnectionLostError, got %v", err)
	}
	if strings.Contains(err.Error(), "runware result") {
		t.Errorf("error %q points a sync task to runware result", err)
	}
}

// detailsReply builds a getTaskDetails reply whose response holds data and
// errors.
func detailsReply(t *testing.T, data []json.RawMessage, errs []map[string]any) []json.RawMessage {
	t.Helper()
	return []json.RawMessage{rawJSON(t, map[string]any{
		fieldTaskType: "getTaskDetails",
		"response": map[string]any{
			"data":   data,
			"errors": errs,
		},
	})}
}

func taskNotFound() error {
	return transport.CreateRunwareError("taskNotFound", "No task found for the provided taskUUID", transport.RunwareErrorDetails{})
}

// runLostSync runs a sync task of taskType whose submission fails with a lost
// reply, then answers each getTaskDetails read with reads in turn.
func runLostSync(t *testing.T, taskType string, args []string, configure func(*Client), reads ...mockResponse) (*mockTransport, []json.RawMessage, error, error) {
	t.Helper()
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(taskType, "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: "lost",
		TaskType: taskType,
	}
	mock := &mockTransport{
		responses: append([]mockResponse{{err: lost}}, reads...),
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	if configure != nil {
		configure(c)
	}
	results, err := c.Run(context.Background(), testModelAIR, args, RunOptions{
		PollInterval: time.Millisecond,
	})
	return mock, results, err, lost
}

// TestClientRun_LostSyncReplyIsReadBack: a sync task whose reply was lost is
// read back with getTaskDetails, through taskNotFound and a recorded task with
// no outcome yet.
func TestClientRun_LostSyncReplyIsReadBack(t *testing.T) {
	image := successItem(t, map[string]any{"imageUUID": "0b3a1f3e-6d1c-4f7a-9a51-6c0f1f5e8d21"})

	mock, results, err, _ := runLostSync(t, "imageInference", nil, nil,
		mockResponse{err: taskNotFound()},
		mockResponse{data: detailsReply(t, nil, nil)},
		mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 || string(results[0]) != string(image) {
		t.Fatalf("expected the recorded result, got %s", results)
	}
	read, ok := mock.captured[1][0].(*GetTaskDetailsRequest)
	if !ok {
		t.Fatalf("second call sent %T, want *GetTaskDetailsRequest", mock.captured[1][0])
	}
	if read.TaskUUID.String() != submittedTaskUUID(t, mock) {
		t.Errorf("getTaskDetails asked for %s, want the submitted task %s", read.TaskUUID, submittedTaskUUID(t, mock))
	}
}

// TestClientRun_LostSyncReplyGivesUpOnNotFound: a task still unknown after the
// wait most likely never arrived, so the original error comes back.
func TestClientRun_LostSyncReplyGivesUpOnNotFound(t *testing.T) {
	noWait := func(c *Client) { c.lostReplyNotFoundWait = 0 }

	_, _, err, lost := runLostSync(t, "imageInference", nil, noWait,
		mockResponse{err: taskNotFound()},
	)

	if !errors.Is(err, lost) {
		t.Fatalf("expected the lost reply's error, got %v", err)
	}
}

// TestClientRun_LostSyncReplyReturnsTheTaskError: a task that failed comes back
// with its own error.
func TestClientRun_LostSyncReplyReturnsTheTaskError(t *testing.T) {
	failure := map[string]any{
		"code":    "invalidPrompt",
		"message": "The prompt was refused",
	}

	_, _, err, lost := runLostSync(t, "imageInference", nil, nil,
		mockResponse{data: detailsReply(t, nil, []map[string]any{failure})},
	)

	if err == nil || errors.Is(err, lost) {
		t.Fatalf("expected the task's own error, got %v", err)
	}
	if !strings.Contains(err.Error(), "invalidPrompt") {
		t.Errorf("error %q does not carry the task's code", err)
	}
}

// TestClientRun_LostSyncReplyGivesUpOnAFailedRead: any read failure other than
// taskNotFound gives up with the original error.
func TestClientRun_LostSyncReplyGivesUpOnAFailedRead(t *testing.T) {
	serverError := transport.CreateRunwareError("internalServerError", "boom", transport.RunwareErrorDetails{})

	_, _, err, lost := runLostSync(t, "imageInference", nil, nil,
		mockResponse{err: serverError},
	)

	if !errors.Is(err, lost) {
		t.Fatalf("expected the lost reply's error, got %v", err)
	}
}

// TestClientRun_LostReplyOfASeveralResultTaskIsNotReadBack: getTaskDetails
// returns one result of a task with several, so such a task is not read back.
func TestClientRun_LostReplyOfASeveralResultTaskIsNotReadBack(t *testing.T) {
	mock, _, err, lost := runLostSync(t, "imageInference", []string{"numberResults=2"}, nil)

	if !errors.Is(err, lost) {
		t.Fatalf("expected the lost reply's error, got %v", err)
	}
	if mock.callCount != 1 {
		t.Errorf("expected no getTaskDetails read, got %d transport calls", mock.callCount)
	}
}

// TestClientRun_LostReplyOfAnUnrecordedTypeIsNotReadBack: getTaskDetails has no
// record of this task type, so it is not read back.
func TestClientRun_LostReplyOfAnUnrecordedTypeIsNotReadBack(t *testing.T) {
	mock, _, err, lost := runLostSync(t, "controlNetPreprocess", nil, nil)

	if !errors.Is(err, lost) {
		t.Fatalf("expected the lost reply's error, got %v", err)
	}
	if mock.callCount != 1 {
		t.Errorf("expected no getTaskDetails read, got %d transport calls", mock.callCount)
	}
}
