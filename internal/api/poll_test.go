package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
// the last one, and moves clock forward by step before answering.
type scriptedTransport struct {
	script [][]json.RawMessage
	clock  *fakeClock
	step   time.Duration
	sends  int
}

func (s *scriptedTransport) Close() error { return nil }

func (s *scriptedTransport) Send(_ context.Context, _ []any) ([]json.RawMessage, error) {
	s.clock.now = s.clock.now.Add(s.step)
	reply := s.script[min(s.sends, len(s.script)-1)]
	s.sends++
	return reply, nil
}

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

// unknownItem is what getResponse answers for a taskUUID it has no record of.
func unknownItem(t *testing.T) json.RawMessage {
	t.Helper()
	return rawJSON(t, map[string]any{
		"taskType":  "getResponse",
		fieldStatus: "processing",
	})
}

func knownProcessingItem(t *testing.T) json.RawMessage {
	t.Helper()
	return rawJSON(t, map[string]any{
		"taskType":  "imageInference",
		fieldStatus: "processing",
	})
}

func pollScripted(t *testing.T, script ...[]json.RawMessage) (*scriptedTransport, []json.RawMessage, error) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(0, 0)}
	tr := &scriptedTransport{
		script: script,
		clock:  clock,
		step:   10 * time.Second,
	}
	c := NewClient(tr, slog.Default())
	c.now = clock.Now
	taskID := uuid.MustParse("7fbf4fc9-5b61-461c-84a4-1e496da4debb")
	results, err := c.Poll(context.Background(), taskID, time.Millisecond, 1, nil)
	return tr, results, err
}

// TestClientPoll_UnknownTaskFailsAfterWait: a task getResponse has no record
// of fails once its rows have said so for the whole wait, instead of polling
// until the context ends.
func TestClientPoll_UnknownTaskFailsAfterWait(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}

	tr, _, err := pollScripted(t, unknown)

	var notFound *TaskNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("expected a TaskNotFoundError, got %v", err)
	}
	if notFound.TaskUUID.String() != "7fbf4fc9-5b61-461c-84a4-1e496da4debb" {
		t.Errorf("TaskUUID = %s", notFound.TaskUUID)
	}
	// The first unknown reply comes at 10s, so the wait ends at 40s, the fourth poll.
	if tr.sends != 4 {
		t.Errorf("expected the error on the 4th poll, got it on poll %d", tr.sends)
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

	_, results, err := pollScripted(t, script...)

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
	known := []json.RawMessage{knownProcessingItem(t)}
	success := []json.RawMessage{successItem(t, nil)}

	_, _, err := pollScripted(t, unknown, unknown, unknown, known, unknown, unknown, unknown, success)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClientPoll_EmptyReplyIsNotUnknown: a reply with no rows says nothing
// about the task, so it does not count toward the wait.
func TestClientPoll_EmptyReplyIsNotUnknown(t *testing.T) {
	unknown := []json.RawMessage{unknownItem(t)}
	empty := []json.RawMessage{}
	success := []json.RawMessage{successItem(t, nil)}

	_, _, err := pollScripted(t, empty, empty, empty, unknown, empty, empty, empty, success)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
