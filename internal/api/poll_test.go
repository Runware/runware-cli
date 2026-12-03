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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
)

// mockTransport is a test double for transport.Transport.
// Send returns pre-configured responses in order; Close is a no-op.
// All tasks arguments passed to Send are recorded in captured for inspection.
type mockTransport struct {
	responses []mockResponse
	callCount int
	captured  [][]any
}

type mockResponse struct {
	data []json.RawMessage
	err  error
}

func (m *mockTransport) Close() error { return nil }
func (m *mockTransport) Send(_ context.Context, tasks []any) ([]json.RawMessage, error) {
	m.captured = append(m.captured, tasks)
	if m.callCount >= len(m.responses) {
		return nil, nil
	}
	r := m.responses[m.callCount]
	m.callCount++
	if r.err != nil {
		return nil, r.err
	}
	return r.data, nil
}

// Compile-time check that mockTransport implements transport.Transport.
var _ transport.Transport = (*mockTransport)(nil)

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("rawJSON: %v", err)
	}
	return b
}

// ---- Client.Poll polling-mechanics tests ----
// Tests for success, progress, and nil-callback behavior live in client_test.go.

// TestClientPoll_TransientErrorKeepsPolling: non-fatal errors are retried.
func TestClientPoll_TransientErrorKeepsPolling(t *testing.T) {
	mock := &mockTransport{
		responses: []mockResponse{
			{err: fmt.Errorf("temporary error")},
			{data: []json.RawMessage{successItem(t, nil)}},
		},
	}

	results, err := NewClient(mock, slog.Default()).Poll(context.Background(), uuid.Nil, time.Millisecond, 1, nil)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Errorf("expected 1 result, got %d", len(results))
	}
}

// TestClientPoll_ConnectionLostKeepsPolling: a poll cut by a dropped WebSocket
// is a read, so polling goes on over the next connection.
func TestClientPoll_ConnectionLostKeepsPolling(t *testing.T) {
	mock := &mockTransport{
		responses: []mockResponse{
			{err: &transport.ConnectionLostError{
				TaskUUID: "x",
				TaskType: "getResponse",
			}},
			{data: []json.RawMessage{successItem(t, nil)}},
		},
	}

	results, err := NewClient(mock, slog.Default()).Poll(context.Background(), uuid.Nil, time.Millisecond, 1, nil)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Errorf("expected 1 result, got %d", len(results))
	}
}

func TestClientPoll_HTTPConnectionDropKeepsPolling(t *testing.T) {
	successReply := rawJSON(t, map[string]any{"data": []json.RawMessage{successItem(t, nil)}})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		_, _ = w.Write(successReply)
	}))
	defer srv.Close()
	tr := dialHTTP(t, "key", srv.URL)

	results, err := NewClient(tr, slog.Default()).Poll(context.Background(), uuid.Nil, time.Millisecond, 1, nil)

	if err != nil {
		t.Fatalf("Poll stopped on a dropped connection: %v", err)
	}
	if len(results) != 1 {
		t.Errorf("expected 1 result, got %d", len(results))
	}
}

// TestClientPoll_AuthErrorFatal: auth errors are returned immediately.
func TestClientPoll_AuthErrorFatal(t *testing.T) {
	mock := &mockTransport{
		responses: []mockResponse{
			{err: transport.CreateRunwareError("invalidApiKey", "unauthorized", transport.RunwareErrorDetails{})},
		},
	}

	_, err := NewClient(mock, slog.Default()).Poll(context.Background(), uuid.Nil, time.Millisecond, 1, nil)
	if !transport.IsAuthError(err) {
		t.Errorf("expected auth error, got %v", err)
	}
	if mock.callCount != 1 {
		t.Errorf("expected exactly 1 call, got %d", mock.callCount)
	}
}

// TestClientPoll_APIErrorFatal: RunwareError is returned immediately.
func TestClientPoll_APIErrorFatal(t *testing.T) {
	mock := &mockTransport{
		responses: []mockResponse{
			{err: transport.CreateRunwareError("unknown", "bad request", transport.RunwareErrorDetails{})},
		},
	}

	_, err := NewClient(mock, slog.Default()).Poll(context.Background(), uuid.Nil, time.Millisecond, 1, nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestClientPoll_ContextCancelled: canceled context returns context.Canceled.
func TestClientPoll_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already canceled

	mock := &mockTransport{
		responses: []mockResponse{
			{data: nil},
		},
	}

	_, err := NewClient(mock, slog.Default()).Poll(ctx, uuid.Nil, time.Millisecond, 1, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected %v, got error: %v", context.Canceled, err)
	}
}

// TestClientPoll_ContextTimeout: timed-out context returns context.DeadlineExceeded.
func TestClientPoll_ContextTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()

	// Never return success — mock returns nil indefinitely.
	mock := &mockTransport{}

	_, err := NewClient(mock, slog.Default()).Poll(ctx, uuid.Nil, time.Millisecond, 1, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected %v, got error: %v", context.DeadlineExceeded, err)
	}
}

// scriptedTransport answers each Send with the next reply of script, repeating
// the last one, and moves clock forward by step before answering. A send whose
// index is in errs fails with that error instead, taking no reply.
type scriptedTransport struct {
	script  [][]json.RawMessage
	errs    map[int]error
	clock   *fakeClock
	step    time.Duration
	sends   int
	replies int
}

func (s *scriptedTransport) Close() error { return nil }

func (s *scriptedTransport) Send(_ context.Context, _ []any) ([]json.RawMessage, error) {
	s.clock.now = s.clock.now.Add(s.step)
	if err, ok := s.errs[s.sends]; ok {
		s.sends++
		return nil, err
	}
	reply := s.script[min(s.replies, len(s.script)-1)]
	s.sends++
	s.replies++
	return reply, nil
}

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

const statusProcessing = "processing"

// unknownItem is what getResponse answers for a taskUUID it has no record of.
func unknownItem(t *testing.T) json.RawMessage {
	t.Helper()
	return rawJSON(t, map[string]any{
		"taskType":  "getResponse",
		fieldStatus: statusProcessing,
	})
}

func knownProcessingItem(t *testing.T) json.RawMessage {
	t.Helper()
	return rawJSON(t, map[string]any{
		fieldTaskType: string(taskTypeImageInference),
		fieldStatus:   statusProcessing,
	})
}

const scriptedTaskUUID = "7fbf4fc9-5b61-461c-84a4-1e496da4debb"

// pollScripted polls through script, each reply step later on a fake clock. A
// real timeout ends a poll that should have stopped, so it fails, not hangs.
func pollScripted(t *testing.T, step time.Duration, script ...[]json.RawMessage) (*scriptedTransport, []json.RawMessage, error) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(0, 0)}
	tr := &scriptedTransport{
		script: script,
		clock:  clock,
		step:   step,
	}
	c := NewClient(tr, slog.Default())
	c.now = clock.Now
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	results, err := c.Poll(ctx, uuid.MustParse(scriptedTaskUUID), time.Millisecond, 1, nil)
	return tr, results, err
}

// TestClientPoll_UnknownTaskFailsAfterWait: a task getResponse has no record
// of fails once its rows have said so for the whole wait, instead of polling
// until the context ends.
func TestClientPoll_UnknownTaskFailsAfterWait(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}

	tr, _, err := pollScripted(t, time.Second, unknown)

	notFound, ok := errors.AsType[*TaskNotFoundError](err)
	if !ok {
		t.Fatalf("expected a TaskNotFoundError, got %v", err)
	}
	if notFound.TaskUUID.String() != scriptedTaskUUID {
		t.Errorf("TaskUUID = %s", notFound.TaskUUID)
	}
	// The first unknown reply comes at 1s, so 30s of them end at 31s, the 31st poll.
	if tr.sends != 31 {
		t.Errorf("expected the error on the 31st poll, got it on poll %d", tr.sends)
	}
	if notFound.Waited != 30*time.Second {
		t.Errorf("Waited = %s, want 30s", notFound.Waited)
	}
	if !strings.Contains(notFound.Error(), scriptedTaskUUID) || !strings.Contains(notFound.Error(), "30s") {
		t.Errorf("error %q does not name the task and the wait", notFound.Error())
	}
	if want := "Only an async task can be read back, or a sync one the API continued as async after its 120 s sync wait"; !strings.Contains(notFound.Error(), want) {
		t.Errorf("error %q does not say %q", notFound.Error(), want)
	}
}

// TestClientPoll_FailedSendRestartsTheWait: a send that fails is no answer, so
// the answers with no record before it and after it are not counted as one
// stretch, as a link that drops for a while would otherwise make them.
func TestClientPoll_FailedSendRestartsTheWait(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	tr := &scriptedTransport{
		script: [][]json.RawMessage{{unknownItem(t)}},
		// The third send, at 30s, fails.
		errs: map[int]error{
			2: errors.New("connection reset"),
		},
		clock: clock,
		step:  10 * time.Second,
	}
	c := NewClient(tr, slog.Default())
	c.now = clock.Now
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.Poll(ctx, uuid.MustParse(scriptedTaskUUID), time.Millisecond, 1, nil)

	notFound, ok := errors.AsType[*TaskNotFoundError](err)
	if !ok {
		t.Fatalf("expected a TaskNotFoundError, got %v", err)
	}
	// No record at 10s and 20s, no answer at 30s, then no record from 40s: the
	// wait counts from 40s and ends at 70s, the 7th send.
	if tr.sends != 7 || notFound.Waited != 30*time.Second {
		t.Errorf("failed on send %d after %s, want send 7 after 30s", tr.sends, notFound.Waited)
	}
}

// TestClientPoll_KnownTaskKeepsPolling: a task getResponse knows is waited for
// however long it takes.
func TestClientPoll_KnownTaskKeepsPolling(t *testing.T) {
	processing := []json.RawMessage{knownProcessingItem(t)}
	script := make([][]json.RawMessage, 0, 10)
	for range 9 {
		script = append(script, processing)
	}
	script = append(script, []json.RawMessage{successItem(t, nil)})

	_, results, err := pollScripted(t, 10*time.Second, script...)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Errorf("expected 1 result, got %d", len(results))
	}
}

// TestClientPoll_KnownRowRestartsTheWait: a row with the task's own type
// restarts the wait, so only an unbroken run of unknown rows ends it.
func TestClientPoll_KnownRowRestartsTheWait(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}
	// Another type than the other tests' rows, so no one type is special.
	known := []json.RawMessage{rawJSON(t, map[string]any{
		fieldTaskType: string(taskTypeVideoInference),
		fieldStatus:   statusProcessing,
	})}
	success := []json.RawMessage{successItem(t, nil)}

	_, _, err := pollScripted(t, 10*time.Second, unknown, unknown, unknown, known, unknown, unknown, unknown, success)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClientPoll_EmptyReplyIsNotUnknown: a reply with no rows says nothing
// about the task, so it breaks a run of no-record replies like a known one.
func TestClientPoll_EmptyReplyIsNotUnknown(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}
	empty := []json.RawMessage{}
	success := []json.RawMessage{successItem(t, nil)}

	// No record at 10s, empty at 20s and 30s, no record again from 40s: 30s
	// after the first no-record reply, but only 10s into the second run.
	_, _, err := pollScripted(t, 10*time.Second, unknown, empty, empty, unknown, unknown, success)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClientPoll_RowsWithoutTaskTypeAreKnown: only a row that says
// getResponse counts as no record, so a row without a taskType does not end
// the wait.
func TestClientPoll_RowsWithoutTaskTypeAreKnown(t *testing.T) {
	untyped := []json.RawMessage{processingItem(t, 0)}
	script := make([][]json.RawMessage, 0, 10)
	for range 9 {
		script = append(script, untyped)
	}
	script = append(script, []json.RawMessage{successItem(t, nil)})

	if _, _, err := pollScripted(t, 10*time.Second, script...); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClientPoll_OneKnownRowMakesTheReplyKnown: a reply is no record of the
// task only when every row says so, wherever its known row is.
func TestClientPoll_OneKnownRowMakesTheReplyKnown(t *testing.T) {
	for name, mixed := range map[string][]json.RawMessage{
		"known row last":  {unknownItem(t), knownProcessingItem(t)},
		"known row first": {knownProcessingItem(t), unknownItem(t)},
	} {
		t.Run(name, func(t *testing.T) {
			script := make([][]json.RawMessage, 0, 10)
			for range 9 {
				script = append(script, mixed)
			}
			script = append(script, []json.RawMessage{successItem(t, nil)})

			if _, _, err := pollScripted(t, 10*time.Second, script...); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// TestClientPoll_ErrorRoundsTheWait: the error gives the wait in whole seconds.
func TestClientPoll_ErrorRoundsTheWait(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}

	// Unknown from one step on: 25 steps of 1.234567891s are 30.864197275s.
	_, _, err := pollScripted(t, 1234567891*time.Nanosecond, unknown)

	if err == nil || !strings.Contains(err.Error(), "after 31s") {
		t.Fatalf("expected the wait rounded to 31s, got %v", err)
	}
}

// TestClientPoll_UnreadableRowIsNotUnknown: a row this client cannot decode is
// no proof the API lacks the task.
func TestClientPoll_UnreadableRowIsNotUnknown(t *testing.T) {
	unreadable := []json.RawMessage{rawJSON(t, map[string]any{
		"taskType":  "imageInference",
		fieldStatus: statusProcessing,
		"progress":  12.5,
	})}
	script := make([][]json.RawMessage, 0, 10)
	for range 9 {
		script = append(script, unreadable)
	}
	script = append(script, []json.RawMessage{successItem(t, nil)})

	if _, _, err := pollScripted(t, 10*time.Second, script...); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClientPoll_DefaultClockReachesTheWait: a client from NewClient times the
// wait with its own clock.
func TestClientPoll_DefaultClockReachesTheWait(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}
	// Far more replies than a 10 ms wait takes at a 1 ms interval, so only a
	// clock that does not move lets them run out.
	responses := make([]mockResponse, 0, 1000)
	for range 1000 {
		responses = append(responses, mockResponse{data: unknown})
	}
	mock := &mockTransport{
		responses: responses,
	}
	c := NewClient(mock, slog.Default())
	c.unknownTaskWait = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.Poll(ctx, uuid.Nil, time.Millisecond, 1, nil)

	if _, ok := errors.AsType[*TaskNotFoundError](err); !ok {
		t.Fatalf("expected a TaskNotFoundError, got %v", err)
	}
}

// TestClientPoll_WaitedIsTheTimeWithNoRecord: the error reports how long the
// answers had no record of the task, which a long poll interval makes longer
// than the wait.
func TestClientPoll_WaitedIsTheTimeWithNoRecord(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}

	_, _, err := pollScripted(t, 7*time.Second, unknown)

	notFound, ok := errors.AsType[*TaskNotFoundError](err)
	if !ok {
		t.Fatalf("expected a TaskNotFoundError, got %v", err)
	}
	// Unknown from 7s on, polled every 7s: 28s is short of the wait, 35s is not.
	if notFound.Waited != 35*time.Second {
		t.Errorf("Waited = %s, want 35s", notFound.Waited)
	}
}
