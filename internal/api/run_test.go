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
// is the source of truth for requirements.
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
		OnSubmit: func(sub Submission) {
			submitted = sub.TaskUUID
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
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(string(taskTypeVideoInference), string(DeliveryMethodAsync)))
	lost := &transport.ConnectionLostError{
		TaskUUID: "lost",
		TaskType: string(taskTypeVideoInference),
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
// with runware result, so its error does not point there.
func TestClientRun_SyncSubmitLostHasNoResultHint(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: "lost",
		TaskType: string(taskTypeImageInference),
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

// TestClientRun_SyncHandedOffKeepsWaitingOnNoRecord: a sync task the server
// handed back still processing, which the API continues as async, is polled
// for however long getResponse has no record of it, as an async one is.
func TestClientRun_SyncHandedOffKeepsWaitingOnNoRecord(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(string(taskTypeImageInference), string(DeliveryMethodSync)))
	unknown := []json.RawMessage{unknownItem(t)}
	script := [][]json.RawMessage{
		{processingItem(t, 0)},
	}
	for range 9 {
		script = append(script, unknown)
	}
	script = append(script, []json.RawMessage{successItem(t, nil)})
	clock := &fakeClock{now: time.Unix(0, 0)}
	tr := &scriptedTransport{
		script: script,
		clock:  clock,
		step:   10 * time.Second,
	}
	c := NewClient(tr, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	c.now = clock.Now
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	results, err := c.Run(ctx, testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// TestClientRun_AsyncTaskKeepsWaitingOnNoRecord: an async task the API
// acknowledged is polled for however long getResponse has no record of it,
// since the acknowledgment shows the API received it. Failing would leave it
// running and billed while the user ran it again.
func TestClientRun_AsyncTaskKeepsWaitingOnNoRecord(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(string(taskTypeVideoInference), string(DeliveryMethodAsync)))
	ack := rawJSON(t, map[string]any{
		fieldTaskType: string(taskTypeVideoInference),
		fieldTaskUUID: "some-uuid",
	})
	script := [][]json.RawMessage{{ack}}
	for range 9 {
		script = append(script, []json.RawMessage{unknownItem(t)})
	}
	script = append(script, []json.RawMessage{successItem(t, nil)})
	clock := &fakeClock{now: time.Unix(0, 0)}
	tr := &scriptedTransport{
		script: script,
		clock:  clock,
		step:   10 * time.Second,
	}
	c := NewClient(tr, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	c.now = clock.Now
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	results, err := c.Run(ctx, testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// TestClientRun_NoWaitReturnsTheAcknowledgment: with NoWait, Run returns the
// async submission's acknowledgment and does not poll, after handing OnSubmit
// the taskUUID and taskType it sent, which the command needs to collect the
// task whatever the acknowledgment carries.
func TestClientRun_NoWaitReturnsTheAcknowledgment(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("videoInference", "async"))
	ack := rawJSON(t, map[string]any{
		fieldTaskType: "videoInference",
		fieldTaskUUID: "some-uuid",
	})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{ack}},
		},
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	// A Run that goes on to poll runs into this, so it fails, not hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var submitted []Submission
	results, err := c.Run(ctx, testModelAIR, nil, RunOptions{
		NoWait: true,
		OnSubmit: func(sub Submission) {
			submitted = append(submitted, sub)
		},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 || string(results[0]) != string(ack) {
		t.Errorf("expected the acknowledgment, got %s", results)
	}
	if len(mock.captured) != 1 {
		t.Fatalf("expected 1 transport call (submit only), got %d", len(mock.captured))
	}
	sent, ok := mock.captured[0][0].(map[string]any)
	if !ok {
		t.Fatalf("submit sent %T, want the payload", mock.captured[0][0])
	}
	want := Submission{
		TaskUUID: sent[fieldTaskUUID].(uuid.UUID),
		TaskType: "videoInference",
	}
	if len(submitted) != 1 || submitted[0] != want {
		t.Errorf("OnSubmit got %+v, want once %+v", submitted, want)
	}
}

// deliverySchema is a request schema whose deliveryMethod offers options, in
// that order, with the first as its default, as the published schemas do.
func deliverySchema(options ...DeliveryMethod) map[string]any {
	reqSchema := requestSchemaWithTaskType("imageInference", string(options[0]))
	oneOf := make([]any, 0, len(options))
	for _, option := range options {
		oneOf = append(oneOf, map[string]any{
			"const": string(option),
		})
	}
	properties, _ := reqSchema["properties"].(map[string]any)
	properties[fieldDeliveryMethod] = map[string]any{
		"oneOf":   oneOf,
		"default": string(options[0]),
	}
	return reqSchema
}

// runNoWait runs a no-wait task, with the async default the command sends,
// against reqSchema and an acknowledgment.
func runNoWait(t *testing.T, reqSchema map[string]any) (*mockTransport, error) {
	t.Helper()
	srv := inferenceSchemaServer(t, reqSchema)
	ack := rawJSON(t, map[string]any{
		fieldTaskType: "imageInference",
	})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{ack}},
		},
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	_, err := c.Run(context.Background(), testModelAIR, nil, RunOptions{
		DeliveryMethod: string(DeliveryMethodAsync),
		NoWait:         true,
	})
	return mock, err
}

// TestClientRun_NoWaitRefusesAModelWithoutAsync: the command sends async by
// default, so a model whose schema offers no async delivery is refused before
// it is sent, with an error that names that cause.
func TestClientRun_NoWaitRefusesAModelWithoutAsync(t *testing.T) {
	mock, err := runNoWait(t, deliverySchema(DeliveryMethodSync))

	if !errors.Is(err, ErrNoWaitNoAsync) {
		t.Fatalf("expected ErrNoWaitNoAsync, got %v", err)
	}
	if len(mock.captured) != 0 {
		t.Errorf("expected nothing sent, got %d transport calls", len(mock.captured))
	}
}

// TestClientRun_NoWaitSendsAModelThatOffersAsync: a schema that offers async
// among other deliveries, sync first as every published schema does, is sent.
func TestClientRun_NoWaitSendsAModelThatOffersAsync(t *testing.T) {
	mock, err := runNoWait(t, deliverySchema(DeliveryMethodSync, DeliveryMethodAsync))

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mock.captured) != 1 {
		t.Errorf("expected the submission alone, got %d transport calls", len(mock.captured))
	}
}

// TestClientRun_AsyncWaitsForEveryResult: an async task that asked for several
// results is polled until one answer carries all of them, not the first.
func TestClientRun_AsyncWaitsForEveryResult(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("videoInference", string(DeliveryMethodAsync)))
	ack := rawJSON(t, map[string]any{
		fieldTaskType: "videoInference",
	})
	mock := &mockTransport{
		responses: []mockResponse{
			{data: []json.RawMessage{ack}},
			{data: []json.RawMessage{successItem(t, nil)}},
			{data: []json.RawMessage{successItem(t, nil), successItem(t, nil)}},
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
	if len(results) != 2 || mock.callCount != 3 {
		t.Errorf("got %d results after %d transport calls, want 2 after the submission and two polls", len(results), mock.callCount)
	}
}

// noWaitRefusalCase sets the delivery of a no-wait run one way.
type noWaitRefusalCase struct {
	name           string
	schemaDefault  string
	deliveryMethod string
	args           []string
}

// TestClientRun_NoWaitRefusesAnythingButAsync: only an async task can be
// collected later, so NoWait refuses every other delivery, however it was set,
// before anything is sent.
func TestClientRun_NoWaitRefusesAnythingButAsync(t *testing.T) {
	for _, tc := range []noWaitRefusalCase{
		{
			name:           "sync by the option",
			schemaDefault:  "async",
			deliveryMethod: "sync",
		},
		{
			name:           "sync as a key=value argument over an async option",
			schemaDefault:  "async",
			deliveryMethod: "async",
			args:           []string{"deliveryMethod=sync"},
		},
		{
			name: "not set anywhere",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", tc.schemaDefault))
			mock := &mockTransport{}
			c := NewClient(mock, slog.Default())
			c.schemaBaseURLOverride = srv.URL + "/"

			_, err := c.Run(context.Background(), testModelAIR, tc.args, RunOptions{
				DeliveryMethod: tc.deliveryMethod,
				NoWait:         true,
			})

			if !errors.Is(err, ErrNoWaitSync) {
				t.Fatalf("expected ErrNoWaitSync, got %v", err)
			}
			if len(mock.captured) != 0 {
				t.Errorf("expected nothing sent, got %d transport calls", len(mock.captured))
			}
		})
	}
}
