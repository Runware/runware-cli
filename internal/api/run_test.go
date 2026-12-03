package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
		TaskUUID: lostTaskUUID,
		TaskType: string(taskTypeVideoInference),
	}
	mock := &mockTransport{
		responses: []mockResponse{
			{err: lost},
		},
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"

	// A Run that goes on to read back or poll runs into this, so it fails, not hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.Run(ctx, testModelAIR, nil, RunOptions{})

	if !errors.Is(err, lost) {
		t.Fatalf("expected the ConnectionLostError, got %v", err)
	}
	want := "runware result " + submittedTaskUUID(t, mock)
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not say %q", err, want)
	}
}

// TestClientRun_SyncSubmitLostSaysWhetherRunwareResultCanReadIt: a sync task
// of a type getTaskDetails does not record is not read back, and its error says
// whether runware result can still collect it, which it never can over a
// transport other than HTTP.
func TestClientRun_SyncSubmitLostSaysWhetherRunwareResultCanReadIt(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("controlNetPreprocess", "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: lostTaskUUID,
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

	requireLostSyncReply(t, err, lost)
	if want := "runware result cannot read back a sync task whose WebSocket dropped"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not say %q", err, want)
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

// detailsReply builds a getTaskDetails reply whose response holds data and
// errors.
func detailsReply(t *testing.T, data []json.RawMessage, errs []map[string]any) []json.RawMessage {
	t.Helper()
	return []json.RawMessage{rawJSON(t, map[string]any{
		fieldTaskType: taskTypeGetTaskDetails,
		fieldResponse: map[string]any{
			"data":      data,
			fieldErrors: errs,
		},
	})}
}

// runningRecord is how getTaskDetails answers while the task runs: its record,
// with a null response.
func runningRecord(t *testing.T) []json.RawMessage {
	t.Helper()
	return []json.RawMessage{rawJSON(t, map[string]any{
		fieldTaskType: taskTypeGetTaskDetails,
		fieldTaskUUID: lostTaskUUID,
		"request":     []any{},
		fieldResponse: nil,
	})}
}

// noOutcomeReplies are getTaskDetails replies that show neither a running task
// nor an outcome, so they may never change.
func noOutcomeReplies(t *testing.T) map[string]mockResponse {
	t.Helper()
	nestedWithNoError := rawJSON(t, map[string]any{
		fieldTaskType: taskTypeGetTaskDetails,
		fieldResponse: map[string]any{
			fieldResponse: map[string]any{fieldTaskType: taskTypeImageInference},
		},
	})
	nestedWithNoCode := rawJSON(t, map[string]any{
		fieldTaskType: taskTypeGetTaskDetails,
		fieldResponse: map[string]any{
			fieldResponse: map[string]any{
				fieldErrors: map[string]any{"additionalDetails": map[string]any{}},
			},
		},
	})
	return map[string]mockResponse{
		"an empty reply": {data: []json.RawMessage{}},
		"a response with neither data nor errors": {data: detailsReply(t, nil, nil)},
		"an item with no response":                {data: []json.RawMessage{rawJSON(t, map[string]any{fieldTaskType: taskTypeGetTaskDetails})}},
		"a nested response with no errors":        {data: []json.RawMessage{nestedWithNoError}},
		"a nested error with no code":             {data: []json.RawMessage{nestedWithNoCode}},
	}
}

// fieldResponse is the key of a getTaskDetails item that holds the task's
// outcome.
const fieldResponse = "response"

// fieldErrors is the key of a task's outcome that holds what it failed with.
const fieldErrors = "errors"

// lostTaskUUID names the task whose reply the tests below lose.
const lostTaskUUID = "lost"

// requireLostSyncReply fails unless err is the lost reply's error, from a task
// sent over a transport other than HTTP, with the word that runware result
// cannot collect it: what a sync task gets when it cannot be read back, or when
// reading it back gives up.
func requireLostSyncReply(t *testing.T, err, lost error) {
	t.Helper()
	lostSync, ok := errors.AsType[*lostSyncReplyError](err)
	if !ok || !errors.Is(err, lost) {
		t.Fatalf("expected the lost reply's error with what runware result can do, got %v", err)
	}
	if want := lost.Error() + ". runware result cannot read back a sync task whose WebSocket dropped"; lostSync.taskUUID == uuid.Nil || err.Error() != want {
		t.Errorf("error %q, want %q for the submitted task", err, want)
	}
}

// refusedDial is the error of a read whose connection could not be opened.
func refusedDial() error {
	return &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: errors.New("connection refused"),
	}
}

func taskNotFound() error {
	return transport.CreateRunwareError("taskNotFound", "No task found for the provided taskUUID", transport.RunwareErrorDetails{})
}

// runLostSync runs a sync task of taskType whose submission fails with a lost
// reply, then answers each getTaskDetails read with reads in turn.
func runLostSync(t *testing.T, taskType string, args []string, configure func(*Client, *RunOptions), reads ...mockResponse) (*mockTransport, []json.RawMessage, error, error) {
	t.Helper()
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(taskType, "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: lostTaskUUID,
		TaskType: taskType,
	}
	mock := &mockTransport{
		responses: append([]mockResponse{{err: lost}}, reads...),
	}
	c := NewClient(mock, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	opts := RunOptions{
		PollInterval: time.Millisecond,
	}
	if configure != nil {
		configure(c, &opts)
	}
	// A read-back that should have ended runs into this, so it fails, not hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	results, err := c.Run(ctx, testModelAIR, args, opts)
	return mock, results, err, lost
}

// TestClientRun_LostSyncReplyIsReadBack: a sync task whose reply was lost is
// read back with getTaskDetails, through taskNotFound and a recorded task with
// no outcome yet.
func TestClientRun_LostSyncReplyIsReadBack(t *testing.T) {
	image := successItem(t, map[string]any{"imageUUID": "0b3a1f3e-6d1c-4f7a-9a51-6c0f1f5e8d21"})

	mock, results, err, _ := runLostSync(t, "imageInference", nil, nil,
		mockResponse{err: taskNotFound()},
		mockResponse{data: runningRecord(t)},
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
	// The mock answers without reading the request, so check what goes on the wire.
	wire, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("marshal the read: %v", err)
	}
	want := `{"taskType":"getTaskDetails","taskUUID":"` + submittedTaskUUID(t, mock) + `"}`
	if read.TaskType != taskTypeGetTaskDetails || string(wire) != want {
		t.Errorf("the read sends %s, want %s", wire, want)
	}
}

// TestClientRun_LostSyncReplyGivesUpOnNotFound: a task still unknown after the
// wait most likely never arrived, so the original error comes back.
func TestClientRun_LostSyncReplyGivesUpOnNotFound(t *testing.T) {
	noWait := func(c *Client, _ *RunOptions) { c.lostReplyNotFoundWait = 0 }

	_, _, err, lost := runLostSync(t, "imageInference", nil, noWait,
		mockResponse{err: taskNotFound()},
	)

	requireLostSyncReply(t, err, lost)
}

// TestClientRun_LostSyncReplyReturnsTheTaskError: a task that failed comes back
// with its own error.
func TestClientRun_LostSyncReplyReturnsTheTaskError(t *testing.T) {
	_, _, err, lost := runLostSync(t, "imageInference", nil, nil,
		mockResponse{data: detailsReply(t, nil, []map[string]any{refusedPrompt()})},
	)

	taskErr, ok := errors.AsType[*transport.RunwareError](err)
	if !ok || errors.Is(err, lost) {
		t.Fatalf("expected the task's own error, got %v", err)
	}
	if taskErr.RawCode != refusedPromptCode || taskErr.Message != refusedPromptMessage {
		t.Errorf("error = %s %q, want the task's %s", taskErr.RawCode, taskErr.Message, refusedPromptCode)
	}
}

// refusedPromptCode and refusedPromptMessage are those of the task error the
// read-back tests record.
const (
	refusedPromptCode    = "invalidPrompt"
	refusedPromptMessage = "The prompt was refused"
)

// refusedPrompt is a task error as getTaskDetails records it.
func refusedPrompt() map[string]any {
	return map[string]any{
		"code":    refusedPromptCode,
		"message": refusedPromptMessage,
	}
}

// TestClientRun_LostSyncReplyTaskErrorNamesTheTask: a task error that names no
// task names the task read back, in what the CLI prints, and one that names a
// task keeps it.
func TestClientRun_LostSyncReplyTaskErrorNamesTheTask(t *testing.T) {
	for name, named := range map[string]string{
		"naming none":   "",
		"naming a task": lostTaskUUID,
	} {
		t.Run(name, func(t *testing.T) {
			failure := refusedPrompt()
			if named != "" {
				failure[fieldTaskUUID] = named
			}

			mock, _, err, _ := runLostSync(t, "imageInference", nil, nil,
				mockResponse{data: detailsReply(t, nil, []map[string]any{failure})},
			)

			want := named
			if want == "" {
				want = submittedTaskUUID(t, mock)
			}
			taskErr, ok := errors.AsType[*transport.RunwareError](err)
			if !ok || taskErr.RawCode != refusedPromptCode || taskErr.TaskUUID != want || taskErr.APIFields()[fieldTaskUUID] != want {
				t.Fatalf("expected the task's error naming %s, got %v, %v", want, err, taskErr.APIFields())
			}
		})
	}
}

// TestClientRun_LostSyncReplyGivesUpOnAFailedRead: any read failure other than
// taskNotFound gives up with the original error.
func TestClientRun_LostSyncReplyGivesUpOnAFailedRead(t *testing.T) {
	refused := transport.CreateRunwareError("invalidTaskUUID", "Invalid taskUUID", transport.RunwareErrorDetails{})

	_, _, err, lost := runLostSync(t, "imageInference", nil, nil,
		mockResponse{err: refused},
	)

	requireLostSyncReply(t, err, lost)
}

// TestClientRun_LostSyncReplyRidesOutAPassingFailure: a server error, a rate
// limit or a gateway's 5xx page, likely in the outage that lost the reply, is
// read through like a connection error, while a 4xx page gives up.
func TestClientRun_LostSyncReplyRidesOutAPassingFailure(t *testing.T) {
	image := successItem(t, nil)
	for name, failure := range map[string]error{
		"a server error": transport.CreateRunwareError("internalServerError", "boom", transport.RunwareErrorDetails{}),
		"a rate limit":   transport.CreateRunwareError("rateLimitExceeded", "slow down", transport.RunwareErrorDetails{}),
		"a gateway page": &transport.UnreadableReplyError{
			StatusCode: http.StatusBadGateway,
			Err:        errors.New("invalid character '<'"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, results, err, _ := runLostSync(t, "imageInference", nil, nil,
				mockResponse{err: failure},
				mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
			)

			if err != nil || len(results) != 1 {
				t.Fatalf("expected the recorded result, got %v, %v", results, err)
			}
		})
	}

	t.Run("a 4xx page", func(t *testing.T) {
		notFound := &transport.UnreadableReplyError{
			StatusCode: http.StatusNotFound,
			Err:        errors.New("invalid character '<'"),
		}
		_, _, err, lost := runLostSync(t, "imageInference", nil, nil,
			mockResponse{err: notFound},
			mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
		)

		requireLostSyncReply(t, err, lost)
	})
}

// TestClientRun_LostReplyOfASeveralResultTaskIsNotReadBack: getTaskDetails
// returns one result of a task with several, so such a task is not read back.
func TestClientRun_LostReplyOfASeveralResultTaskIsNotReadBack(t *testing.T) {
	mock, _, err, lost := runLostSync(t, "imageInference", []string{"numberResults=2"}, nil)

	requireLostSyncReply(t, err, lost)
	if len(mock.captured) != 1 {
		t.Errorf("expected no getTaskDetails read, got %d transport calls", len(mock.captured))
	}
}

// TestClientRun_LostReplyOfAnUnrecordedTypeIsNotReadBack: getTaskDetails has no
// record of this task type, so it is not read back.
func TestClientRun_LostReplyOfAnUnrecordedTypeIsNotReadBack(t *testing.T) {
	mock, _, err, lost := runLostSync(t, "controlNetPreprocess", nil, nil)

	requireLostSyncReply(t, err, lost)
	if len(mock.captured) != 1 {
		t.Errorf("expected no getTaskDetails read, got %d transport calls", len(mock.captured))
	}
}

// TestClientRun_LostReplyOfAOneResultTaskIsReadBack: an explicit numberResults
// of 1 is one result.
func TestClientRun_LostReplyOfAOneResultTaskIsReadBack(t *testing.T) {
	image := successItem(t, nil)

	_, results, err, _ := runLostSync(t, "imageInference", []string{"numberResults=1"}, nil,
		mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
	)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyReadBackDefaultsTheInterval: no poll interval reads
// every 2 seconds, instead of failing to start the ticker.
func TestClientRun_LostReplyReadBackDefaultsTheInterval(t *testing.T) {
	image := successItem(t, nil)
	noInterval := func(_ *Client, opts *RunOptions) { opts.PollInterval = 0 }

	_, results, err, _ := runLostSync(t, "imageInference", nil, noInterval,
		mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
	)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyReadBackSkipsAnEmptyReply: a reply with no item says
// nothing about the task.
func TestClientRun_LostReplyReadBackSkipsAnEmptyReply(t *testing.T) {
	image := successItem(t, nil)

	_, results, err, _ := runLostSync(t, "imageInference", nil, nil,
		mockResponse{data: []json.RawMessage{}},
		mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
	)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyReadBackWaitsOutARunningTask: getTaskDetails shows a
// null response for as long as the task runs, so the read-back reads on until
// the result is there, however far past its waits, as Poll does with a task
// that is processing.
func TestClientRun_LostReplyReadBackWaitsOutARunningTask(t *testing.T) {
	running := mockResponse{data: runningRecord(t)}
	reads := make([]mockResponse, 0, 101)
	// At least 100 ms of reads, far past the waits below.
	for range 100 {
		reads = append(reads, running)
	}
	reads = append(reads, mockResponse{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)})
	shortWaits := func(c *Client, _ *RunOptions) {
		c.lostReplyOutcomeWait = time.Millisecond
		c.lostReplyNotFoundWait = time.Millisecond
	}

	_, results, err, _ := runLostSync(t, "imageInference", nil, shortWaits, reads...)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyReadBackGivesUpOnRepliesWithNoOutcome: replies that
// show neither a running task nor an outcome give up with the original error
// once they have for the whole wait, rather than wait for the caller.
func TestClientRun_LostReplyReadBackGivesUpOnRepliesWithNoOutcome(t *testing.T) {
	for name, read := range noOutcomeReplies(t) {
		t.Run(name, func(t *testing.T) {
			reads := make([]mockResponse, 0, 2000)
			for range 2000 {
				reads = append(reads, read)
			}
			shortWait := func(c *Client, _ *RunOptions) { c.lostReplyOutcomeWait = 30 * time.Millisecond }

			mock, _, err, lost := runLostSync(t, "imageInference", nil, shortWait, reads...)

			requireLostSyncReply(t, err, lost)
			if len(mock.captured) > len(reads) {
				t.Errorf("the read-back ran through all %d reads instead of giving up after the wait", len(reads))
			}
		})
	}
}

// TestClientRun_LostReplyReadBackReadsPastRepliesWithNoOutcome: a reply with no
// outcome does not end the read-back while its wait lasts.
func TestClientRun_LostReplyReadBackReadsPastRepliesWithNoOutcome(t *testing.T) {
	for name, read := range noOutcomeReplies(t) {
		t.Run(name, func(t *testing.T) {
			_, results, err, _ := runLostSync(t, "imageInference", nil, nil,
				read,
				mockResponse{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)},
			)

			if err != nil || len(results) != 1 {
				t.Fatalf("expected the recorded result, got %v, %v", results, err)
			}
		})
	}
}

// TestClientRun_LostReplyRunningRecordRestartsTheOutcomeWait: a record that
// shows the task running ends a run of replies with no outcome, so the next one
// starts a fresh wait.
func TestClientRun_LostReplyRunningRecordRestartsTheOutcomeWait(t *testing.T) {
	empty := mockResponse{data: []json.RawMessage{}}
	running := mockResponse{data: runningRecord(t)}
	reads := []mockResponse{empty}
	// At least 40 ms of reads, past the 30 ms wait below.
	for range 40 {
		reads = append(reads, running)
	}
	reads = append(reads,
		empty,
		mockResponse{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)},
	)
	shortWait := func(c *Client, _ *RunOptions) { c.lostReplyOutcomeWait = 30 * time.Millisecond }

	_, results, err, _ := runLostSync(t, "imageInference", nil, shortWait, reads...)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// nestedFailureCase is a failure getTaskDetails records nested one level down,
// with details as its additionalDetails, and the message its error must carry.
type nestedFailureCase struct {
	name    string
	details any
	message string
}

// TestClientRun_LostReplyReadBackReturnsANestedFailure: getTaskDetails has
// recorded a failure that came after the server's sync wait one level down,
// with its error as one object, and the read-back returns that error rather
// than give up on it.
func TestClientRun_LostReplyReadBackReturnsANestedFailure(t *testing.T) {
	const code = "invalidProviderContent"
	for _, tc := range []nestedFailureCase{
		{
			name:    "with what the provider said",
			details: map[string]any{"responseContent": "Content blocked by the provider"},
			message: "Content blocked by the provider",
		},
		{
			name:    "with nothing more",
			message: code,
		},
		{
			name:    "with what the provider said as an object",
			details: map[string]any{"responseContent": map[string]any{"error": "blocked"}},
			message: code,
		},
		{
			name:    "with details that are not an object",
			details: "blocked",
			message: code,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nested := rawJSON(t, map[string]any{
				fieldTaskType: taskTypeGetTaskDetails,
				fieldResponse: map[string]any{
					fieldResponse: map[string]any{
						fieldErrors: map[string]any{
							"errorCode":         code,
							"additionalDetails": tc.details,
						},
						fieldTaskType: taskTypeImageInference,
						fieldTaskUUID: lostTaskUUID,
					},
					"connectionSessionUUID": "0b3a1f3e-6d1c-4f7a-9a51-6c0f1f5e8d21",
				},
			})

			_, _, err, _ := runLostSync(t, "imageInference", nil, nil,
				mockResponse{data: []json.RawMessage{nested}},
			)

			failure, ok := errors.AsType[*transport.RunwareError](err)
			if !ok || failure.RawCode != code || failure.Message != tc.message || failure.TaskUUID != lostTaskUUID || failure.TaskType != string(taskTypeImageInference) {
				t.Fatalf("expected the task's %s error saying %q, got %v", code, tc.message, err)
			}
		})
	}
}

// TestClientRun_LostReplyNestedFailureNamesTheTaskReadBack: a failure recorded
// one level down that names no task, or names it in a form this client cannot
// read, still comes back with its code and names the task the read-back was
// reading.
func TestClientRun_LostReplyNestedFailureNamesTheTaskReadBack(t *testing.T) {
	for name, task := range map[string]map[string]any{
		"naming none": {},
		"naming it in other types": {
			fieldTaskType: 5,
			fieldTaskUUID: map[string]any{"uuid": lostTaskUUID},
		},
	} {
		t.Run(name, func(t *testing.T) {
			failure := map[string]any{
				fieldErrors: map[string]any{"errorCode": "invalidProviderContent"},
			}
			maps.Copy(failure, task)
			nested := rawJSON(t, map[string]any{
				fieldTaskType: taskTypeGetTaskDetails,
				fieldResponse: map[string]any{fieldResponse: failure},
			})

			mock, _, err, _ := runLostSync(t, "imageInference", nil, nil,
				mockResponse{data: []json.RawMessage{nested}},
			)

			got, ok := errors.AsType[*transport.RunwareError](err)
			if !ok || got.RawCode != "invalidProviderContent" || got.TaskUUID != submittedTaskUUID(t, mock) || got.TaskType != "" {
				t.Fatalf("expected the task's error naming the submitted task, got %v", err)
			}
		})
	}
}

// TestClientRun_LostReplyOnlyARunningRecordRestartsTheOutcomeWait: a read that
// finds no record of the task, or fails, shows no running task either, so the
// wait on replies with no outcome goes on through it.
func TestClientRun_LostReplyOnlyARunningRecordRestartsTheOutcomeWait(t *testing.T) {
	for name, between := range map[string]mockResponse{
		"taskNotFound":  {err: taskNotFound()},
		"a failed read": {err: refusedDial()},
	} {
		t.Run(name, func(t *testing.T) {
			empty := mockResponse{data: []json.RawMessage{}}
			reads := []mockResponse{empty}
			// At least 40 ms of reads, past the 30 ms wait below.
			for range 40 {
				reads = append(reads, between)
			}
			reads = append(reads,
				empty,
				mockResponse{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)},
			)
			waits := func(c *Client, _ *RunOptions) {
				c.lostReplyOutcomeWait = 30 * time.Millisecond
				c.lostReplyNotFoundWait = time.Hour
				c.lostReplyUnreachableWait = time.Hour
			}

			_, _, err, lost := runLostSync(t, "imageInference", nil, waits, reads...)

			requireLostSyncReply(t, err, lost)
		})
	}
}

// slowReadTransport answers as mockTransport does, but takes delay over the
// call numbered slowCall, counted from 0.
type slowReadTransport struct {
	mockTransport
	slowCall int
	delay    time.Duration
}

func (s *slowReadTransport) Send(ctx context.Context, tasks []any) ([]json.RawMessage, error) {
	if len(s.captured) == s.slowCall {
		time.Sleep(s.delay)
	}
	return s.mockTransport.Send(ctx, tasks)
}

// TestClientRun_LostReplyOutcomeWaitCountsFromTheRead: the wait on replies
// with no outcome counts from the start of the read that brought the first of
// them, as the wait on failing reads does, so a read that took the whole wait
// to bring none ends the read-back.
func TestClientRun_LostReplyOutcomeWaitCountsFromTheRead(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: lostTaskUUID,
		TaskType: string(taskTypeImageInference),
	}
	tr := &slowReadTransport{
		responses: []mockResponse{
			{err: lost},
			{data: []json.RawMessage{}},
			{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)},
		},
		slowCall: 1,
		delay:    40 * time.Millisecond,
	}
	c := NewClient(tr, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	c.lostReplyOutcomeWait = 30 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.Run(ctx, testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})

	requireLostSyncReply(t, err, lost)
}

// TestClientRun_LostReplyReadBackGivesUpOnAnUnreadableItem: an item that is
// not task details, or whose response cannot be decoded, gives up with the
// original error at once.
func TestClientRun_LostReplyReadBackGivesUpOnAnUnreadableItem(t *testing.T) {
	for name, item := range map[string]json.RawMessage{
		"an item that is not an object":          json.RawMessage(`"not an object"`),
		"an item that is null":                   json.RawMessage(`null`),
		"a response that is not an object":       json.RawMessage(`{"taskType":"getTaskDetails","response":"not an object"}`),
		"a response whose errors are not a list": json.RawMessage(`{"taskType":"getTaskDetails","response":{"errors":{"errorCode":"invalidProviderContent"}}}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err, lost := runLostSync(t, "imageInference", nil, nil,
				mockResponse{data: []json.RawMessage{item}},
			)

			requireLostSyncReply(t, err, lost)
		})
	}
}

// TestClientRun_LostReplyReadBackRidesOutANetworkError: a read that fails to
// reach the API is tried again, since the failure that lost the reply can last
// a moment.
func TestClientRun_LostReplyReadBackRidesOutANetworkError(t *testing.T) {
	image := successItem(t, nil)
	refused := refusedDial()

	_, results, err, _ := runLostSync(t, "imageInference", nil, nil,
		mockResponse{err: refused},
		mockResponse{data: detailsReply(t, []json.RawMessage{image}, nil)},
	)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyReadBackGivesUpOnAnotherError: only taskNotFound is
// waited through, so another error from getTaskDetails gives up at once.
func TestClientRun_LostReplyReadBackGivesUpOnAnotherError(t *testing.T) {
	other := transport.CreateRunwareError("modelNotFound", "No such model", transport.RunwareErrorDetails{})

	mock, _, err, lost := runLostSync(t, "imageInference", nil, nil,
		mockResponse{err: other},
	)

	requireLostSyncReply(t, err, lost)
	if len(mock.captured) != 2 {
		t.Errorf("expected one read, got %d transport calls", len(mock.captured))
	}
}

// cancelingTransport answers like mockTransport, and cancels the run on the
// call numbered cancelOn, before answering it.
type cancelingTransport struct {
	mockTransport
	cancelOn int
	cancel   context.CancelFunc
}

func (c *cancelingTransport) Send(ctx context.Context, tasks []any) ([]json.RawMessage, error) {
	if c.callCount+1 == c.cancelOn {
		c.cancel()
	}
	return c.mockTransport.Send(ctx, tasks)
}

// stoppedReadBackCase stops a read-back on call cancelOn, after reads.
type stoppedReadBackCase struct {
	name     string
	cancelOn int
	reads    []mockResponse
}

// TestClientRun_LostReplyReadBackOfAProcessingItemIsPolled: a read-back that
// brings an item still processing goes on as a reply that came back processing
// does: getResponse follows the task until it ends.
func TestClientRun_LostReplyReadBackOfAProcessingItemIsPolled(t *testing.T) {
	processing := successItem(t, map[string]any{fieldStatus: "processing"})
	image := successItem(t, nil)

	mock, results, err, _ := runLostSync(t, "imageInference", nil, nil,
		mockResponse{data: detailsReply(t, []json.RawMessage{processing}, nil)},
		mockResponse{data: []json.RawMessage{image}},
	)

	if err != nil || len(results) != 1 || string(results[0]) != string(image) {
		t.Fatalf("expected the polled result, got %s, %v", results, err)
	}
	poll, err := json.Marshal(mock.captured[2][0])
	if err != nil {
		t.Fatalf("marshal the third request: %v", err)
	}
	if !strings.Contains(string(poll), `"taskType":"getResponse"`) {
		t.Errorf("the third request is %s, want a getResponse poll", poll)
	}
}

// httpReadBackCase is a read-back over HTTP that ends without the task's
// outcome: details is what every getTaskDetails read answers, and stopAt is the
// read at which the caller stops, or 0 to let it give up.
type httpReadBackCase struct {
	name    string
	details string
	stopAt  int32
}

// TestClientRun_LostReplyOverHTTPSaysRunwareResultCanReadItBack: over HTTP the
// API hands a sync task that runs past its 120 s wait over to async, even once
// the connection dropped, so a read-back that ends without the outcome says
// runware result can still collect the task then, and names it.
func TestClientRun_LostReplyOverHTTPSaysRunwareResultCanReadItBack(t *testing.T) {
	for _, tc := range []httpReadBackCase{
		{
			name:    "stopped by the caller",
			details: `{"data":[{"taskType":"getTaskDetails","request":[],"response":null}]}`,
			stopAt:  3,
		},
		{
			name:    "given up",
			details: `{"data":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var reads atomic.Int32
			var submitted atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var tasks []map[string]any
				json.NewDecoder(r.Body).Decode(&tasks) //nolint:errcheck,gosec
				if n := reads.Add(1); n > 1 {
					if n == tc.stopAt {
						cancel()
					}
					io.WriteString(w, tc.details) //nolint:errcheck,gosec
					return
				}
				submitted.Store(fmt.Sprint(tasks[0][fieldTaskUUID]))
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					return
				}
				conn.Close() //nolint:errcheck,gosec
			}))
			defer srv.Close()
			tr, err := transport.DialHTTP(ctx, "key", srv.URL, slog.Default(), transport.WithTimeout(5*time.Second))
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			c := NewClient(tr, slog.Default())
			c.schemaBaseURLOverride = schema.URL + "/"
			c.lostReplyOutcomeWait = 30 * time.Millisecond

			_, err = c.Run(ctx, testModelAIR, nil, RunOptions{
				PollInterval: time.Millisecond,
			})

			want := "runware result " + fmt.Sprint(submitted.Load()) + " can still read it back if it ran past the server's 120 s sync wait"
			if _, lost := errors.AsType[*transport.ConnectionLostError](err); !lost || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v, want a lost reply that says %q", err, want)
			}
		})
	}
}

// TestNewClient_LostReplyWaits pins the read-back's waits: changing one changes
// how long a run waits before it reports responseLost.
func TestNewClient_LostReplyWaits(t *testing.T) {
	c := NewClient(&mockTransport{}, slog.Default())
	for name, got := range map[string]time.Duration{
		"taskNotFound":            c.lostReplyNotFoundWait,
		"failing reads":           c.lostReplyUnreachableWait,
		"replies with no outcome": c.lostReplyOutcomeWait,
	} {
		if got != 30*time.Second {
			t.Errorf("the wait on %s is %v, want 30s", name, got)
		}
	}
}

// TestClientRun_StoppedReadBackStillNamesTheTask: a read-back the caller stops
// returns an error that says the task may have run and that the CLI prints even
// when interrupted.
func TestClientRun_StoppedReadBackStillNamesTheTask(t *testing.T) {
	for _, tc := range []stoppedReadBackCase{
		{
			name:     "while waiting for the next read",
			cancelOn: 2,
			reads:    []mockResponse{{data: runningRecord(t)}},
		},
		{
			name:     "after a failed read",
			cancelOn: 2,
			reads:    []mockResponse{{err: errors.New("read failed")}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := inferenceSchemaServer(t, requestSchemaWithTaskType("imageInference", "sync"))
			lost := &transport.ConnectionLostError{
				TaskUUID: lostTaskUUID,
				TaskType: string(taskTypeImageInference),
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tr := &cancelingTransport{
				responses: append([]mockResponse{{err: lost}}, tc.reads...),
				cancelOn:  tc.cancelOn,
				cancel:    cancel,
			}
			c := NewClient(tr, slog.Default())
			c.schemaBaseURLOverride = srv.URL + "/"

			_, err := c.Run(ctx, testModelAIR, nil, RunOptions{
				PollInterval: time.Millisecond,
			})

			if !errors.Is(err, context.Canceled) || !errors.Is(err, lost) {
				t.Fatalf("expected an error that is both the interruption and the lost reply, got %v", err)
			}
			if _, ok := err.(interface{ Resumable() }); !ok {
				t.Errorf("error %T is not resumable, so an interrupted run would not print it", err)
			}
			if stopped, _ := errors.AsType[*readBackStoppedError](err); stopped == nil || stopped.taskUUID.String() != submittedTaskUUID(t, &tr.mockTransport) {
				t.Errorf("the stopped read-back does not name the submitted task: %v", err)
			}
			// The CLI prints only the text: it must name the task, say it may
			// have run, and say whether runware result can still collect it,
			// which it never can over a transport other than HTTP.
			for _, want := range []string{
				lost.Error(),
				"Reading it back stopped (" + context.Canceled.Error() + ") before it showed the task's outcome",
				"runware result cannot read back a sync task whose WebSocket dropped",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not say %q", err, want)
				}
			}
		})
	}
}

// TestCanReadBack_RecordedTypes: every type getTaskDetails records can be read
// back with one result, and no other.
func TestCanReadBack_RecordedTypes(t *testing.T) {
	recorded := []string{
		string(taskTypeImageInference),
		"3dInference",
		"imageCaption",
		"videoCaption",
		"caption",
		"audioTranscription",
		"promptEnhance",
		"imageUpscale",
		"upscale",
		"imageBackgroundRemoval",
		"removeBackground",
		"imageMasking",
		"photoMaker",
		string(taskTypeVideoInference),
		"audioInference",
		"textInference",
		"vectorize",
		"training",
		"tools",
	}
	for _, taskType := range recorded {
		if !canReadBack(taskType, map[string]any{}) {
			t.Errorf("canReadBack(%s) = false, want true", taskType)
		}
	}
	if len(detailsTaskTypes) != len(recorded) {
		t.Errorf("detailsTaskTypes has %d types, want the %d recorded ones", len(detailsTaskTypes), len(recorded))
	}
	for _, taskType := range []string{"controlNetPreprocess", "imageUpload", "mediaStorage", "getResponse"} {
		if canReadBack(taskType, map[string]any{}) {
			t.Errorf("canReadBack(%s) = true, want false", taskType)
		}
	}
}

// TestClientRun_LostReplyReadBackRestartsTheUnreachableWait: a read that
// reaches the API restarts the wait, so only failures in a row end it.
func TestClientRun_LostReplyReadBackRestartsTheUnreachableWait(t *testing.T) {
	refused := refusedDial()
	running := mockResponse{data: runningRecord(t)}
	reads := []mockResponse{{err: refused}}
	// At least 40 ms of reads that reach the API, past the 30 ms wait below.
	for range 40 {
		reads = append(reads, running)
	}
	reads = append(reads,
		mockResponse{err: refused},
		mockResponse{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)},
	)
	shortWait := func(c *Client, _ *RunOptions) { c.lostReplyUnreachableWait = 30 * time.Millisecond }

	_, results, err, _ := runLostSync(t, "imageInference", nil, shortWait, reads...)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyReadBackStopsRetryingAnUnreachableAPI: reads that keep
// failing with a connection error give up once they have for the whole wait.
func TestClientRun_LostReplyReadBackStopsRetryingAnUnreachableAPI(t *testing.T) {
	refused := refusedDial()
	reads := make([]mockResponse, 0, 500)
	for range 500 {
		reads = append(reads, mockResponse{err: refused})
	}
	shortWait := func(c *Client, _ *RunOptions) { c.lostReplyUnreachableWait = 30 * time.Millisecond }

	mock, _, err, lost := runLostSync(t, "imageInference", nil, shortWait, reads...)

	requireLostSyncReply(t, err, lost)
	if len(mock.captured) >= 500 {
		t.Errorf("the read-back ran through all %d failing reads instead of giving up after the wait", len(mock.captured))
	}
}

// TestClientRun_LostReplyTaskNotFoundRestartsTheUnreachableWait: a taskNotFound
// answer shows the API is reachable again, so the next connection error starts
// a fresh wait.
func TestClientRun_LostReplyTaskNotFoundRestartsTheUnreachableWait(t *testing.T) {
	refused := refusedDial()
	reads := []mockResponse{{err: refused}}
	// At least 40 ms of taskNotFound, past the 30 ms unreachable wait below.
	for range 40 {
		reads = append(reads, mockResponse{err: taskNotFound()})
	}
	reads = append(reads,
		mockResponse{err: refused},
		mockResponse{data: detailsReply(t, []json.RawMessage{successItem(t, nil)}, nil)},
	)
	waits := func(c *Client, _ *RunOptions) {
		c.lostReplyNotFoundWait = time.Hour
		c.lostReplyUnreachableWait = 30 * time.Millisecond
	}

	_, results, err, _ := runLostSync(t, "imageInference", nil, waits, reads...)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplyOfSeveralPromptVersionsIsNotReadBack: promptEnhance
// counts its results in promptVersions, and getTaskDetails returns only one.
func TestClientRun_LostReplyOfSeveralPromptVersionsIsNotReadBack(t *testing.T) {
	mock, _, err, lost := runLostSync(t, "promptEnhance", []string{"promptVersions=3"}, nil)

	requireLostSyncReply(t, err, lost)
	if len(mock.captured) != 1 {
		t.Errorf("expected no getTaskDetails read, got %d transport calls", len(mock.captured))
	}
}

// TestClientRun_LostReplyOfOnePromptVersionIsReadBack: an explicit
// promptVersions of 1 is one result.
func TestClientRun_LostReplyOfOnePromptVersionIsReadBack(t *testing.T) {
	prompt := successItem(t, nil)

	_, results, err, _ := runLostSync(t, "promptEnhance", []string{"promptVersions=1"}, nil,
		mockResponse{data: detailsReply(t, []json.RawMessage{prompt}, nil)},
	)

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the recorded result, got %v, %v", results, err)
	}
}

// TestClientRun_LostReplySpentWaitSendsNoRead: once the unreachable wait has
// run out between two reads, the read-back gives up without sending another.
func TestClientRun_LostReplySpentWaitSendsNoRead(t *testing.T) {
	spendBetweenReads := func(c *Client, opts *RunOptions) {
		c.lostReplyUnreachableWait = 50 * time.Millisecond
		opts.PollInterval = 200 * time.Millisecond
	}

	mock, _, err, lost := runLostSync(t, "imageInference", nil, spendBetweenReads,
		mockResponse{err: refusedDial()},
	)

	requireLostSyncReply(t, err, lost)
	if len(mock.captured) != 2 {
		t.Errorf("expected the submission and one read, got %d transport calls", len(mock.captured))
	}
}

// readDeadlineTransport fails its first call with lost and its second, the
// first read, with a connection error after pause. It records when each read
// started and the deadline it was given, and fails every later read outright.
type readDeadlineTransport struct {
	lost      error
	pause     time.Duration
	calls     int
	starts    []time.Time
	deadlines []time.Time
}

func (r *readDeadlineTransport) Close() error { return nil }

func (r *readDeadlineTransport) Send(ctx context.Context, _ []any) ([]json.RawMessage, error) {
	r.calls++
	if r.calls == 1 {
		return nil, r.lost
	}
	deadline, _ := ctx.Deadline()
	r.starts = append(r.starts, time.Now())
	r.deadlines = append(r.deadlines, deadline)
	if r.calls == 2 {
		time.Sleep(r.pause)
		return nil, refusedDial()
	}
	return nil, errors.New("read failed")
}

// TestClientRun_LostReplyReadGetsWhatIsLeftOfTheWait: every read must end when
// the unreachable wait does, counted from the first read that failed, so the
// read after a failed one gets what is left of it, no more and no less.
func TestClientRun_LostReplyReadGetsWhatIsLeftOfTheWait(t *testing.T) {
	const wait = time.Second
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(string(taskTypeImageInference), "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: lostTaskUUID,
		TaskType: string(taskTypeImageInference),
	}
	tr := &readDeadlineTransport{
		lost:  lost,
		pause: 200 * time.Millisecond,
	}
	c := NewClient(tr, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	c.lostReplyUnreachableWait = wait
	// Far enough that the read deadlines, not this one, are what the reads get.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.Run(ctx, testModelAIR, nil, RunOptions{
		PollInterval: time.Millisecond,
	})

	requireLostSyncReply(t, err, lost)
	if len(tr.deadlines) != 2 {
		t.Fatalf("expected two reads, got %d", len(tr.deadlines))
	}
	// Each read gets exactly what is left of the wait, neither more nor less.
	// The slack covers the time between the client starting a read and this
	// transport seeing it, well under the pause.
	const slack = 50 * time.Millisecond
	for i, deadline := range tr.deadlines {
		if off := deadline.Sub(tr.starts[0]) - wait; off > slack || off < -slack {
			t.Errorf("read %d ends %s off the end of the wait", i+1, off)
		}
	}
}

// stallingTransport fails its first call with lost, then holds every other one
// until its context ends, as a read waiting on a reconnect would. It records
// when the first read began.
type stallingTransport struct {
	lost      error
	calls     int
	readStart time.Time
}

func (s *stallingTransport) Close() error { return nil }

func (s *stallingTransport) Send(ctx context.Context, _ []any) ([]json.RawMessage, error) {
	s.calls++
	if s.calls == 1 {
		return nil, s.lost
	}
	if s.calls == 2 {
		s.readStart = time.Now()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestClientRun_LostReplyReadThatStallsIsBounded: a read that hangs, waiting on
// a reconnect or a timeout, counts against the unreachable wait instead of
// holding the read-back past it, and once it fails past the wait the read-back
// gives up at once rather than at the next tick.
func TestClientRun_LostReplyReadThatStallsIsBounded(t *testing.T) {
	srv := inferenceSchemaServer(t, requestSchemaWithTaskType(string(taskTypeImageInference), "sync"))
	lost := &transport.ConnectionLostError{
		TaskUUID: lostTaskUUID,
		TaskType: string(taskTypeImageInference),
	}
	tr := &stallingTransport{lost: lost}
	c := NewClient(tr, slog.Default())
	c.schemaBaseURLOverride = srv.URL + "/"
	c.lostReplyUnreachableWait = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// A tick long past the wait, so giving up at the next one shows.
	const interval = 500 * time.Millisecond
	_, err := c.Run(ctx, testModelAIR, nil, RunOptions{
		PollInterval: interval,
	})

	requireLostSyncReply(t, err, lost)
	if tr.readStart.IsZero() {
		t.Fatal("the read-back sent no read")
	}
	if held := time.Since(tr.readStart); held > interval/2 {
		t.Errorf("the read-back gave up %s after its read began, past the 50ms wait", held)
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
		TaskType: string(taskTypeVideoInference),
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

// TestClientRun_NoWaitRefusesAnythingButAsync: only an async task's result can
// always be collected later, so NoWait refuses every other delivery, however it
// was set, before anything is sent.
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
