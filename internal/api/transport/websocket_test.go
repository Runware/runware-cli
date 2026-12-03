package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Compile-time check: WSTransport implements Transport.
var _ Transport = (*WSTransport)(nil)

const (
	testTaskTypePing      = "ping"
	testTaskTypeInference = "inference"
)

// testTask is a typed outbound task for transport tests.
type testTask struct {
	TaskType       string `json:"taskType"`
	TaskUUID       string `json:"taskUUID"`
	NumberResults  int    `json:"numberResults,omitempty"`
	DeliveryMethod string `json:"deliveryMethod,omitempty"`
	Ping           bool   `json:"ping,omitempty"`
}

// testResultItem is a generic typed item for test server data frames.
type testResultItem struct {
	TaskType string `json:"taskType"`
	TaskUUID string `json:"taskUUID,omitempty"`
	Pong     bool   `json:"pong,omitempty"`
	Seq      int    `json:"seq,omitempty"`
	V        int    `json:"v,omitempty"`
	Done     bool   `json:"done,omitempty"`
}

// testErrorItem is a wire-format error item for test server error frames.
// RunwareError cannot be used here: it has no JSON marshal tags and no MarshalJSON.
type testErrorItem struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	TaskType string `json:"taskType,omitempty"`
	TaskUUID string `json:"taskUUID,omitempty"`
}

// testErrorEnvelope wraps error items in the standard {"errors":[...]} frame.
type testErrorEnvelope struct {
	Errors []testErrorItem `json:"errors"`
}

// testSingularErrorEnvelope wraps a single error in the {"error":{...}} frame.
type testSingularErrorEnvelope struct {
	Error testErrorItem `json:"error"`
}

// mustMarshal marshals v to a json.RawMessage, failing the test immediately on error.
func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("mustMarshal: %v", err)
	}
	return b
}

// makeDataFrame builds a {"data":[...]} server frame using wsEnvelope.
func makeDataFrame(t *testing.T, items ...any) []byte {
	t.Helper()
	raws := make([]json.RawMessage, len(items))
	for i, item := range items {
		raws[i] = mustMarshal(t, item)
	}
	return mustMarshal(t, wsEnvelope{Data: raws})
}

// wsTestServer is a minimal WebSocket test server that handles the auth
// handshake and allows the test to enqueue frames to send back to the client.
type wsTestServer struct {
	server    *httptest.Server
	upgrader  websocket.Upgrader
	authReply []byte                // what to send after receiving the auth frame
	handler   func(*websocket.Conn) // optional; overrides default if set
}

func newWSTestServer(authReply []byte) *wsTestServer {
	ts := &wsTestServer{
		authReply: authReply,
		upgrader:  websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }},
	}
	ts.server = httptest.NewServer(http.HandlerFunc(ts.serve))
	return ts
}

func (ts *wsTestServer) serve(w http.ResponseWriter, r *http.Request) {
	conn, err := ts.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close() //nolint:errcheck,gosec

	if ts.handler != nil {
		ts.handler(conn)
		return
	}

	// Default: read the auth frame and reply with authReply.
	_, _, err = conn.ReadMessage()
	if err != nil {
		return
	}
	conn.WriteMessage(websocket.TextMessage, ts.authReply) //nolint:errcheck,gosec
	// Keep connection open until client closes.
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

// wsURL converts an httptest server URL to a ws:// URL.
func wsURL(s *httptest.Server) string {
	return "ws" + strings.TrimPrefix(s.URL, "http")
}

func authSuccessReply(t *testing.T, sessionUUID string) []byte {
	t.Helper()
	return makeDataFrame(t, wsAuthData{TaskType: wsAuthTaskType, ConnectionSessionUUID: sessionUUID})
}

func authErrorReply(t *testing.T, code, message string) []byte {
	t.Helper()
	return mustMarshal(t, testErrorEnvelope{Errors: []testErrorItem{
		{Code: code, Message: message, TaskType: wsAuthTaskType},
	}})
}

// --- Existing tests (unchanged behavior) ---

func TestWSTransport_ErrNoAPIKey(t *testing.T) {
	_, err := DialWS(context.Background(), "", "ws://localhost", slog.Default())
	if !errors.Is(err, ErrNoAPIKey) {
		t.Fatalf("expected ErrNoAPIKey, got %v", err)
	}
}

func TestWSTransport_DialAuthFailure(t *testing.T) {
	srv := newWSTestServer(authErrorReply(t, "invalidApiKey", "invalid key"))
	defer srv.server.Close()

	_, err := DialWS(context.Background(), "bad-key", wsURL(srv.server), slog.Default())
	if err == nil {
		t.Fatal("expected auth error, got nil")
	}
	if !IsAuthError(err) {
		t.Errorf("expected IsAuthError=true, got %v", err)
	}
}

func TestWSTransport_DialSuccess(t *testing.T) {
	srv := newWSTestServer(authSuccessReply(t, "test-session-uuid"))
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "valid-key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("unexpected DialWS error: %v", err)
	}
	if tr.sessionUUID != "test-session-uuid" {
		t.Errorf("expected sessionUUID=%q, got %q", "test-session-uuid", tr.sessionUUID)
	}
	tr.Close() //nolint:errcheck,gosec
}

func TestWSTransport_SendReceive(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000001"
	resultFrame := makeDataFrame(t, testResultItem{
		TaskType: testTaskTypePing,
		TaskUUID: taskUUID,
		Pong:     true,
	})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		// Auth handshake.
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec

		// Receive task frame, reply with result.
		conn.ReadMessage()                                    //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, resultFrame) //nolint:errcheck,gosec

		// Keep open.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypePing, TaskUUID: taskUUID, Ping: true}}
	results, err := tr.Send(context.Background(), tasks)
	if err != nil {
		t.Fatalf("Send error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	var got testResultItem
	if err := json.Unmarshal(results[0], &got); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !got.Pong {
		t.Errorf("expected pong=true in result, got %v", got.Pong)
	}
}

// testModelResultItem is a result whose model is an object, not the string
// an inference task sends.
type testModelResultItem struct {
	TaskType string         `json:"taskType"`
	TaskUUID string         `json:"taskUUID"`
	Model    map[string]any `json:"model"`
}

// TestWSTransport_SendReceivesAResultWhoseModelIsNotAString: inbound frames
// decode into the same task metadata as outbound tasks, so a result whose model
// is not a string must still reach its request.
func TestWSTransport_SendReceivesAResultWhoseModelIsNotAString(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000002"
	resultFrame := makeDataFrame(t, testModelResultItem{
		TaskType: testTaskTypePing,
		TaskUUID: taskUUID,
		Model:    map[string]any{"name": "a model"},
	})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, resultFrame)                //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec
	// A result that never reaches its request runs into this, so it fails, not hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	task := testTask{
		TaskType: testTaskTypePing,
		TaskUUID: taskUUID,
		Ping:     true,
	}

	results, err := tr.Send(ctx, []any{task})

	if err != nil || len(results) != 1 {
		t.Fatalf("expected the result, got %d results, %v", len(results), err)
	}
}

func TestWSTransport_SendServerError(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000002"
	errFrame := mustMarshal(t, testErrorEnvelope{Errors: []testErrorItem{
		{Code: "quotaExceeded", Message: "quota exceeded", TaskUUID: taskUUID},
	}})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, errFrame)                   //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID}}
	_, err = tr.Send(context.Background(), tasks)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var re *RunwareError
	if !errors.As(err, &re) {
		t.Fatalf("expected *RunwareError, got %T: %v", err, err)
	}
	if re.Code != CodeQuota {
		t.Errorf("expected CodeQuota, got %v", re.Code)
	}
}

func TestWSTransport_SendErrorAllowedValuesObject(t *testing.T) {
	// Regression: the API can send allowedValues as a JSON object with numeric
	// string keys. The frame must still parse and surface the error instead of
	// being dropped (which left Send hanging forever).
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000007"
	errFrame := []byte(`{"errors":[{
		"code": "invalidCategory",
		"message": "Invalid value for 'category' parameter.",
		"parameter": "category",
		"allowedValues": {"0": "checkpoint", "1": "lora"},
		"taskUUID": "` + taskUUID + `"
	}]}`)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, errFrame)                   //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID}}
	_, err = tr.Send(context.Background(), tasks)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var re *RunwareError
	if !errors.As(err, &re) {
		t.Fatalf("expected *RunwareError, got %T: %v", err, err)
	}
	if re.Code != CodeValidation {
		t.Errorf("expected CodeValidation, got %v", re.Code)
	}
	want := []string{"checkpoint", "lora"}
	if !slices.Equal(re.AllowedValues, want) {
		t.Errorf("AllowedValues = %v, want %v", re.AllowedValues, want)
	}
}

func TestWSTransport_SendStream(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000008"
	statusFrame := func(status string) []byte {
		return []byte(`{"data":[{"taskType":"modelUpload","taskUUID":"` + taskUUID + `","status":"` + status + `"}]}`)
	}

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		// Stream multiple frames for the same task UUID.
		conn.WriteMessage(websocket.TextMessage, statusFrame("validated"))  //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, statusFrame("downloaded")) //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, statusFrame("ready"))      //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	var statuses []string
	err = tr.SendStream(context.Background(), testTask{TaskType: "modelUpload", TaskUUID: taskUUID}, func(frame json.RawMessage) (bool, error) {
		var item struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(frame, &item); err != nil {
			return false, err
		}
		statuses = append(statuses, item.Status)
		return item.Status == "ready", nil
	})
	if err != nil {
		t.Fatalf("SendStream error: %v", err)
	}
	want := []string{"validated", "downloaded", "ready"}
	if !slices.Equal(statuses, want) {
		t.Errorf("statuses = %v, want %v", statuses, want)
	}

	// The in-flight entry must be deregistered after the stream completes.
	tr.inflightMu.RLock()
	_, stillInflight := tr.inflight[taskUUID]
	tr.inflightMu.RUnlock()
	if stillInflight {
		t.Error("in-flight entry not cleaned up after stream completion")
	}
}

func TestWSTransport_SendStreamErrorFrame(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000009"
	errFrame := mustMarshal(t, testErrorEnvelope{Errors: []testErrorItem{
		{Code: "invalidCategory", Message: "bad category", TaskUUID: taskUUID},
	}})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, errFrame)                   //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	err = tr.SendStream(context.Background(), testTask{TaskType: "modelUpload", TaskUUID: taskUUID}, func(json.RawMessage) (bool, error) {
		return false, nil
	})
	var re *RunwareError
	if !errors.As(err, &re) {
		t.Fatalf("expected *RunwareError, got %T: %v", err, err)
	}
	if re.Code != CodeValidation {
		t.Errorf("expected CodeValidation, got %v", re.Code)
	}
}

func TestWSTransport_ContextCancellation(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000003"

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		// Read the task frame but never reply.
		conn.ReadMessage() //nolint:errcheck,gosec
		// Keep connection open so the client times out via context.
		time.Sleep(5 * time.Second)
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	tasks := []any{testTask{TaskType: testTaskTypePing, TaskUUID: taskUUID}}
	_, err = tr.Send(ctx, tasks)
	if err == nil {
		t.Fatal("expected context error, got nil")
	}
	if ctx.Err() == nil {
		t.Errorf("expected context to be done, but it is not; err=%v", err)
	}
}

func TestWSTransport_DisconnectDrainsInflight(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000004"

	// This channel lets the test synchronise with the server handler.
	serverReceivedTask := make(chan struct{})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		close(serverReceivedTask)
		// Never reply — Disconnect should unblock the Send.
		time.Sleep(5 * time.Second)
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}

	tasks := []any{testTask{TaskType: testTaskTypePing, TaskUUID: taskUUID}}

	errCh := make(chan error, 1)
	go func() {
		_, err := tr.Send(context.Background(), tasks)
		errCh <- err
	}()

	// Wait until the server has received the task, then close.
	<-serverReceivedTask
	tr.Close() //nolint:errcheck,gosec

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected connection error after Close, got nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Send did not unblock after Close")
	}
}

// TestWSTransport_NoUUIDResponseDispatch verifies that a server response
// carrying only a taskType (no taskUUID) is still dispatched correctly to the
// waiting Send call via the FIFO type queue.
func TestWSTransport_NoUUIDResponseDispatch(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000006"

	// Server responds with taskType but no taskUUID — the exact ping shape.
	pingResponseNoUUID := makeDataFrame(t, testResultItem{
		TaskType: testTaskTypePing,
		Pong:     true,
		// intentionally no TaskUUID
	})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, pingResponseNoUUID)         //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypePing, TaskUUID: taskUUID, Ping: true}}
	results, err := tr.Send(context.Background(), tasks)
	if err != nil {
		t.Fatalf("Send error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	var got testResultItem
	if err := json.Unmarshal(results[0], &got); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !got.Pong {
		t.Errorf("expected pong=true in result, got %v", got.Pong)
	}
}

// TestWSTransport_DialAuthNoSession verifies that DialWS fails when the
// server's auth response is missing connectionSessionUUID.
func TestWSTransport_DialAuthNoSession(t *testing.T) {
	noSessionReply := makeDataFrame(t, wsAuthData{TaskType: wsAuthTaskType})
	srv := newWSTestServer(noSessionReply)
	defer srv.server.Close()

	_, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err == nil {
		t.Fatal("expected error for missing connectionSessionUUID, got nil")
	}
	var re *RunwareError
	if !errors.As(err, &re) {
		t.Fatalf("expected *RunwareError, got %T: %v", err, re)
	}
	if re.Code != CodeServerError {
		t.Errorf("expected CodeServerError, got %v", re.Code)
	}
	if IsAuthError(err) {
		t.Errorf("an accepted key must not be reported as an auth error: %v", err)
	}
}

// TestWSTransport_DialTimeout verifies that DialWS returns promptly when the
// server never replies to the auth frame, using the context deadline.
func TestWSTransport_DialTimeout(t *testing.T) {
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage() //nolint:errcheck,gosec // read auth, never reply
		time.Sleep(5 * time.Second)
	}
	defer srv.server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := DialWS(ctx, "key", wsURL(srv.server), slog.Default())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if elapsed > 2*time.Second {
		t.Errorf("DialWS took too long (%v); expected < 2s", elapsed)
	}
}

// TestWSTransport_CloseIsTerminal verifies that Send returns an error
// after Close has been called.
func TestWSTransport_CloseIsTerminal(t *testing.T) {
	srv := newWSTestServer(authSuccessReply(t, "sid"))
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	tr.Close() //nolint:errcheck,gosec

	_, err = tr.Send(context.Background(), []any{})
	if err == nil {
		t.Fatal("expected error after Close, got nil")
	}
}

// TestWSTransport_SingularErrorField verifies that a server frame using the
// singular {"error":{...}} shape (rather than {"errors":[...]}) is correctly
// routed to the waiting Send call.
func TestWSTransport_SingularErrorField(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000007"
	singularErrFrame := mustMarshal(t, testSingularErrorEnvelope{
		Error: testErrorItem{Code: "quotaExceeded", Message: "quota exceeded", TaskUUID: taskUUID},
	})

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, singularErrFrame)           //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID}}
	_, err = tr.Send(context.Background(), tasks)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var re *RunwareError
	if !errors.As(err, &re) {
		t.Fatalf("expected *RunwareError, got %T: %v", err, err)
	}
	if re.Code != CodeQuota {
		t.Errorf("expected CodeQuota, got %v", re.Code)
	}
}

// TestWSTransport_MultiResult verifies that a task with numberResults:3 collects
// all three items delivered in a single server frame before Send returns.
func TestWSTransport_MultiResult(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000008"
	multiFrame := makeDataFrame(t,
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 1},
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 2},
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 3},
	)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, multiFrame)                 //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID, NumberResults: 3}}
	results, err := tr.Send(context.Background(), tasks)
	if err != nil {
		t.Fatalf("Send error: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	for i, raw := range results {
		var got testResultItem
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal result %d: %v", i, err)
		}
		if got.Seq != i+1 {
			t.Errorf("result %d: expected seq=%d, got %d", i, i+1, got.Seq)
		}
	}
}

// TestWSTransport_MultiResultMultiFrame verifies that a task with numberResults:3
// collects all three items even when the server delivers them across two frames.
func TestWSTransport_MultiResultMultiFrame(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000009"
	frame1 := makeDataFrame(t,
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 1},
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 2},
	)
	frame2 := makeDataFrame(t,
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 3},
	)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, frame1)                     //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, frame2)                     //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID, NumberResults: 3}}
	results, err := tr.Send(context.Background(), tasks)
	if err != nil {
		t.Fatalf("Send error: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
}

// TestWSTransport_AsyncSubmitSingleAck verifies that an async submit with
// numberResults>1 returns on the single acknowledgment frame instead of
// blocking forever waiting for numberResults frames (the actual results are
// delivered later via getResponse polling).
func TestWSTransport_AsyncSubmitSingleAck(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000010"
	ack := makeDataFrame(t,
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID},
	)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, ack)                        //nolint:errcheck,gosec
		// Deliberately send nothing further: an async submit is acknowledged once.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{
		TaskType:       testTaskTypeInference,
		TaskUUID:       taskUUID,
		NumberResults:  2,
		DeliveryMethod: deliveryMethodAsync,
	}}

	done := make(chan struct{})
	var results []json.RawMessage
	var sendErr error
	go func() {
		results, sendErr = tr.Send(context.Background(), tasks)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Send hung on async submit with numberResults=2 (expected single-ack return)")
	}
	if sendErr != nil {
		t.Fatalf("Send error: %v", sendErr)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 ack result, got %d", len(results))
	}
}

// TestWSTransport_GetResponseBurstMultiResult verifies that a getResponse poll
// returns every result item from the reply, even though they all arrive in a
// single frame keyed to the same taskUUID and the request carries no
// numberResults (which would otherwise cap collection at one).
func TestWSTransport_GetResponseBurstMultiResult(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000011"
	reply := makeDataFrame(t,
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 1},
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 2},
	)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, reply)                      //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithPollBurstWindow(50*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: wsGetResponseTaskType, TaskUUID: taskUUID}}
	results, err := tr.Send(context.Background(), tasks)
	if err != nil {
		t.Fatalf("Send error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 burst results, got %d", len(results))
	}
}

// TestWSTransport_GetResponseBurstSingleItem verifies that a getResponse poll
// returning a single item (e.g. a "processing" status) returns promptly after
// the idle window rather than blocking for more items that never come.
func TestWSTransport_GetResponseBurstSingleItem(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000012"
	reply := makeDataFrame(t,
		testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID, Seq: 1},
	)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, reply)                      //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithPollBurstWindow(50*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: wsGetResponseTaskType, TaskUUID: taskUUID}}

	done := make(chan struct{})
	var results []json.RawMessage
	var sendErr error
	go func() {
		results, sendErr = tr.Send(context.Background(), tasks)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Send hung on single-item getResponse poll")
	}
	if sendErr != nil {
		t.Fatalf("Send error: %v", sendErr)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// TestWSTransport_PingSent verifies that keepAlive sends a ping frame to the
// server within the configured ping interval.
func TestWSTransport_PingSent(t *testing.T) {
	pingSeen := make(chan struct{}, 1)

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frames []wsHeartbeatRequest
			if json.Unmarshal(msg, &frames) == nil {
				for _, f := range frames {
					if f.TaskType == wsPingTaskType {
						select {
						case pingSeen <- struct{}{}:
						default:
						}
					}
				}
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithPingInterval(50*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	select {
	case <-pingSeen:
		// pass
	case <-time.After(500 * time.Millisecond):
		t.Fatal("keepAlive ping not sent within timeout")
	}
}

// TestWSTransport_AutoReconnect verifies that after a connection drop the
// transport reconnects automatically and subsequent Send calls succeed.
func TestWSTransport_AutoReconnect(t *testing.T) {
	const (
		taskUUID1 = "aaaaaaaa-0000-0000-0000-00000000000a"
		taskUUID2 = "aaaaaaaa-0000-0000-0000-00000000000b"
	)
	result1 := makeDataFrame(t, testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID1, V: 1})
	result2 := makeDataFrame(t, testResultItem{TaskType: testTaskTypeInference, TaskUUID: taskUUID2, V: 2})

	var (
		connMu    sync.Mutex
		connCount int
	)
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()

		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		conn.ReadMessage()                                                   //nolint:errcheck,gosec

		if n == 1 {
			// Reply and immediately drop the connection.
			conn.WriteMessage(websocket.TextMessage, result1) //nolint:errcheck,gosec
			conn.Close()                                      //nolint:errcheck,gosec
			return
		}
		// Second+ connection: serve task2.
		conn.WriteMessage(websocket.TextMessage, result2) //nolint:errcheck,gosec
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	// First send — succeeds on the first connection.
	tasks1 := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID1}}
	if _, err := tr.Send(context.Background(), tasks1); err != nil {
		t.Fatalf("first Send: %v", err)
	}

	// Give the transport time to detect the drop and reconnect.
	time.Sleep(200 * time.Millisecond)

	// Second send — must succeed on the new connection.
	tasks2 := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID2}}
	results, err := tr.Send(context.Background(), tasks2)
	if err != nil {
		t.Fatalf("second Send after reconnect: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// TestWSTransport_DropFailsInFlightSend verifies that a Send waiting for its
// reply fails at the drop with a ConnectionLostError naming its task, since the
// API does not deliver the reply on the resumed session, and that the
// transport reconnects for the next Send.
func TestWSTransport_DropFailsInFlightSend(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-00000000000c"
	const nextUUID = "aaaaaaaa-0000-0000-0000-00000000000d"

	var (
		connMu    sync.Mutex
		connCount int
	)
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()

		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec

		if n == 1 {
			conn.ReadMessage() //nolint:errcheck,gosec // task frame
			conn.Close()       //nolint:errcheck,gosec // drop before replying
			return
		}
		// Later connections answer every task they read, as the API would
		// answer a new request. Nothing is replayed.
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var tasks []testTask
			if json.Unmarshal(msg, &tasks) != nil {
				continue
			}
			for _, task := range tasks {
				result := testResultItem{
					TaskType: task.TaskType,
					TaskUUID: task.TaskUUID,
					Done:     true,
				}
				conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, result)) //nolint:errcheck,gosec
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	task := testTask{
		TaskType:       testTaskTypeInference,
		TaskUUID:       taskUUID,
		DeliveryMethod: deliveryMethodAsync,
	}
	done := make(chan error, 1)
	go func() {
		_, err := tr.Send(context.Background(), []any{task})
		done <- err
	}()

	select {
	case err := <-done:
		var lost *ConnectionLostError
		if !errors.As(err, &lost) {
			t.Fatalf("expected a ConnectionLostError, got %v", err)
		}
		if lost.TaskUUID != taskUUID || lost.TaskType != testTaskTypeInference || lost.DeliveryMethod != deliveryMethodAsync {
			t.Errorf("ConnectionLostError names %s %s %s, want %s %s %s", lost.DeliveryMethod, lost.TaskType, lost.TaskUUID, deliveryMethodAsync, testTaskTypeInference, taskUUID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight Send was still waiting 5s after the drop")
	}

	next := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: nextUUID,
	}
	results, err := tr.Send(context.Background(), []any{next})
	if err != nil {
		t.Fatalf("Send after the reconnect: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result after the reconnect, got %d", len(results))
	}
}

// TestWSTransport_InactivityDropFailsInFlightSend verifies that a connection
// dropped for inactivity fails the request waiting on it, as a read error does,
// and that the next Send goes over the new connection.
func TestWSTransport_InactivityDropFailsInFlightSend(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-00000000000e"
	const nextUUID = "aaaaaaaa-0000-0000-0000-00000000000f"

	var (
		connMu    sync.Mutex
		connCount int
	)
	firstClosed := make(chan struct{})
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()

		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec

		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				if n == 1 {
					close(firstClosed)
				}
				return
			}
			if n == 1 {
				// Stay silent: no reply to the task or to any ping.
				continue
			}
			var tasks []testTask
			if json.Unmarshal(msg, &tasks) != nil {
				continue
			}
			for _, task := range tasks {
				result := testResultItem{
					TaskType: task.TaskType,
					TaskUUID: task.TaskUUID,
					Done:     true,
				}
				conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, result)) //nolint:errcheck,gosec
			}
		}
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithPingInterval(20*time.Millisecond),
		WithInactivityTimeout(100*time.Millisecond),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	task := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: taskUUID,
	}
	done := make(chan error, 1)
	go func() {
		_, err := tr.Send(context.Background(), []any{task})
		done <- err
	}()

	select {
	case err := <-done:
		lost, ok := errors.AsType[*ConnectionLostError](err)
		if !ok {
			t.Fatalf("expected a ConnectionLostError, got %v", err)
		}
		if lost.TaskUUID != taskUUID {
			t.Errorf("ConnectionLostError names task %s, want %s", lost.TaskUUID, taskUUID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight Send was still waiting 5s after the inactivity drop")
	}

	next := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: nextUUID,
	}
	results, err := tr.Send(context.Background(), []any{next})
	if err != nil {
		t.Fatalf("Send after the reconnect: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result after the reconnect, got %d", len(results))
	}
	select {
	case <-firstClosed:
	case <-time.After(5 * time.Second):
		t.Error("the connection dropped for inactivity was never closed")
	}
}

// fullStreamServer serves a first connection that reads a stream task and
// unanswered more tasks, sends the stream one frame for its callback to hold and
// enough behind it to fill its buffer, then drops. Later connections answer
// every task they read.
func fullStreamServer(t *testing.T, streamUUID string, unanswered int) *wsTestServer {
	t.Helper()
	var (
		connMu    sync.Mutex
		connCount int
	)
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()

		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec

		if n == 1 {
			for range unanswered + 1 {
				conn.ReadMessage() //nolint:errcheck,gosec
			}
			for range streamChanBuffer + 1 {
				frame := testResultItem{
					TaskType: testTaskTypeInference,
					TaskUUID: streamUUID,
				}
				conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, frame)) //nolint:errcheck,gosec
			}
			conn.Close() //nolint:errcheck,gosec
			return
		}
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var tasks []testTask
			if json.Unmarshal(msg, &tasks) != nil {
				continue
			}
			for _, task := range tasks {
				result := testResultItem{
					TaskType: task.TaskType,
					TaskUUID: task.TaskUUID,
					Done:     true,
				}
				conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, result)) //nolint:errcheck,gosec
			}
		}
	}
	return srv
}

// streamHeldAtDrop starts a stream whose callback holds its first frame until
// release is closed, then answers every frame with keepReading. It returns at
// once: callers wait for the drop with waitRetired.
func streamHeldAtDrop(t *testing.T, tr *WSTransport, streamUUID string, release <-chan struct{}, keepReading bool) <-chan error {
	t.Helper()
	stream := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: streamUUID,
	}
	streamDone := make(chan error, 1)
	go func() {
		first := true
		streamDone <- tr.SendStream(context.Background(), stream, func(json.RawMessage) (bool, error) {
			if first {
				first = false
				<-release
			}
			return !keepReading, nil
		})
	}()
	return streamDone
}

func liveConn(tr *WSTransport) *websocket.Conn {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.conn
}

// waitRetired waits until original is no longer the live connection, which a
// reconnect that has already finished cannot undo.
func waitRetired(t *testing.T, tr *WSTransport, original *websocket.Conn) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for liveConn(tr) == original {
		if time.Now().After(deadline) {
			t.Fatal("the drop never retired the connection")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitNoGoroutine waits until no goroutine is running fn, a function name as
// it appears in a stack trace.
func waitNoGoroutine(t *testing.T, fn string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if !strings.Contains(string(buf[:n]), fn) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a goroutine is still running %s 5s later", fn)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestWSTransport_DropWithFullStreamBufferStillReconnects verifies that a
// stream whose buffer is full when the connection drops, and whose callback then
// returns without reading it, holds up neither the other requests' errors, nor
// the reconnect, nor the next Send.
func TestWSTransport_DropWithFullStreamBufferStillReconnects(t *testing.T) {
	const streamUUID = "aaaaaaaa-0000-0000-0000-000000000010"
	const nextUUID = "aaaaaaaa-0000-0000-0000-000000000011"
	const unanswered = 8

	srv := fullStreamServer(t, streamUUID, unanswered)
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	original := liveConn(tr)
	release := make(chan struct{})
	streamDone := streamHeldAtDrop(t, tr, streamUUID, release, false)
	// Several requests share the drop with the full stream, so whatever order the
	// errors go out in, some come after the stream's.
	pendingDone := make(chan error, unanswered)
	for i := range unanswered {
		pending := testTask{
			TaskType: testTaskTypeInference,
			TaskUUID: fmt.Sprintf("aaaaaaaa-0000-0000-0000-0000000001%02d", i),
		}
		go func() {
			_, err := tr.Send(context.Background(), []any{pending})
			pendingDone <- err
		}()
	}

	waitRetired(t, tr, original)
	for range unanswered {
		select {
		case err := <-pendingDone:
			if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
				t.Fatalf("expected an unanswered Send to fail with a ConnectionLostError, got %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("an unanswered Send got no error 5s after the drop")
		}
	}
	close(release)
	if err := <-streamDone; err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	// The stream's error had no room in its full buffer, and the stream stopped
	// reading, so the goroutine holding that error must give up.
	waitNoGoroutine(t, "transport.failLost.func")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: nextUUID,
	}
	results, err := tr.Send(ctx, []any{next})
	if err != nil {
		t.Fatalf("Send after a drop with a full stream buffer: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// TestWSTransport_DropWithFullStreamBufferReachesTheStream verifies that a stream
// whose buffer is full at the drop, and which goes on reading, gets the
// ConnectionLostError after the frames it had not read yet.
func TestWSTransport_DropWithFullStreamBufferReachesTheStream(t *testing.T) {
	const streamUUID = "aaaaaaaa-0000-0000-0000-000000000020"

	srv := fullStreamServer(t, streamUUID, 0)
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	original := liveConn(tr)
	release := make(chan struct{})
	streamDone := streamHeldAtDrop(t, tr, streamUUID, release, true)
	waitRetired(t, tr, original)
	close(release)

	select {
	case err := <-streamDone:
		lost, ok := errors.AsType[*ConnectionLostError](err)
		if !ok {
			t.Fatalf("expected the stream to end with a ConnectionLostError, got %v", err)
		}
		if lost.TaskUUID != streamUUID {
			t.Errorf("ConnectionLostError names task %s, want %s", lost.TaskUUID, streamUUID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was still waiting 5s after reading its buffered frames")
	}
}

// TestWSTransport_DropWithFullPollBufferLeavesNoGoroutine verifies that a Send
// that stops reading with a poll's buffer full, here because it was still
// waiting for its first task when the drop failed that one, leaves no goroutine
// holding the poll's error.
func TestWSTransport_DropWithFullPollBufferLeavesNoGoroutine(t *testing.T) {
	const firstUUID = "aaaaaaaa-0000-0000-0000-000000000030"
	const pollUUID = "aaaaaaaa-0000-0000-0000-000000000031"

	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		// Fill the poll's buffer while the first task goes unanswered, then drop.
		for range streamChanBuffer {
			row := testResultItem{
				TaskType: wsGetResponseTaskType,
				TaskUUID: pollUUID,
			}
			conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, row)) //nolint:errcheck,gosec
		}
		conn.Close() //nolint:errcheck,gosec
	}
	defer srv.server.Close()

	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(time.Hour))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	first := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: firstUUID,
	}
	poll := testTask{
		TaskType: wsGetResponseTaskType,
		TaskUUID: pollUUID,
	}
	_, err = tr.Send(context.Background(), []any{first, poll})
	lost, ok := errors.AsType[*ConnectionLostError](err)
	if !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
	if lost.TaskUUID != firstUUID {
		t.Errorf("ConnectionLostError names task %s, want %s", lost.TaskUUID, firstUUID)
	}
	waitNoGoroutine(t, "transport.failLost.func")
}

// answeringServer serves connections that answer every task they read, except
// that first, when set, runs on the first connection after its auth instead.
func answeringServer(t *testing.T, first func(*websocket.Conn)) *wsTestServer {
	t.Helper()
	var (
		connMu    sync.Mutex
		connCount int
	)
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()

		conn.ReadMessage()                                                   //nolint:errcheck,gosec
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		if n == 1 && first != nil {
			first(conn)
			return
		}
		answerAll(t, conn)
	}
	return srv
}

// answerAll answers every task read on conn with one result, until the
// connection ends.
func answerAll(t *testing.T, conn *websocket.Conn) {
	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var tasks []testTask
		if json.Unmarshal(msg, &tasks) != nil {
			continue
		}
		for _, task := range tasks {
			if task.TaskUUID == "" {
				continue
			}
			result := testResultItem{
				TaskType: task.TaskType,
				TaskUUID: task.TaskUUID,
				Done:     true,
			}
			conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, result)) //nolint:errcheck,gosec
		}
	}
}

func sendOne(ctx context.Context, tr *WSTransport, taskUUID string) ([]json.RawMessage, error) {
	task := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: taskUUID,
	}
	return tr.Send(ctx, []any{task})
}

// TestWSTransport_StreamThatStopsReadingKeepsTheReaderGoing verifies that a
// stream whose callback returns while frames keep coming, more than its buffer
// holds, leaves the reader free for the next request's reply.
func TestWSTransport_StreamThatStopsReadingKeepsTheReaderGoing(t *testing.T) {
	const streamUUID = "aaaaaaaa-0000-0000-0000-000000000050"
	srv := answeringServer(t, func(conn *websocket.Conn) {
		conn.ReadMessage() //nolint:errcheck,gosec // the stream task
		for range 4 * streamChanBuffer {
			frame := testResultItem{
				TaskType: testTaskTypeInference,
				TaskUUID: streamUUID,
			}
			conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, frame)) //nolint:errcheck,gosec
		}
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var tasks []testTask
			if json.Unmarshal(msg, &tasks) != nil {
				continue
			}
			for _, task := range tasks {
				result := testResultItem{
					TaskType: task.TaskType,
					TaskUUID: task.TaskUUID,
					Done:     true,
				}
				conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, result)) //nolint:errcheck,gosec
			}
		}
	})
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	stream := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: streamUUID,
	}
	err = tr.SendStream(context.Background(), stream, func(json.RawMessage) (bool, error) {
		// Stop only once the buffer is full, so the reader is waiting to hand
		// over the next frame when the stream stops reading.
		waitFullBuffer(t, tr, streamUUID)
		return true, nil
	})
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := sendOne(ctx, tr, "aaaaaaaa-0000-0000-0000-000000000051"); err != nil {
		t.Fatalf("Send after a stream stopped reading: %v", err)
	}
}

// TestWSTransport_WriteCutByADropGoesOutOnTheNextConnection verifies that a
// request whose write a drop stopped, so it never left, goes out over the next
// connection instead of failing.
func TestWSTransport_WriteCutByADropGoesOutOnTheNextConnection(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000052"
	drop := make(chan struct{})
	srv := answeringServer(t, func(conn *websocket.Conn) {
		<-drop
		conn.Close() //nolint:errcheck,gosec
	})
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec
	original := liveConn(tr)

	// Hold the writer, as a ping being written would, so the Send registers its
	// request and waits to write it while the drop happens.
	tr.writeMu.Lock()
	type sendResult struct {
		results []json.RawMessage
		err     error
	}
	done := make(chan sendResult, 1)
	go func() {
		results, err := sendOne(context.Background(), tr, taskUUID)
		done <- sendResult{
			results: results,
			err:     err,
		}
	}()
	waitInflight(t, tr, taskUUID)
	close(drop)
	waitRetired(t, tr, original)
	tr.writeMu.Unlock()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Send whose write the drop cut: %v", r.err)
		}
		if len(r.results) != 1 {
			t.Fatalf("expected 1 result, got %d", len(r.results))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Send was still waiting 5s after the drop")
	}
}

// TestWSTransport_RetiringAnOldConnectionLeavesTheLiveOneAlone verifies that a
// late retirement of a connection already replaced, such as its reader seeing
// its own close, changes nothing on the live connection.
func TestWSTransport_RetiringAnOldConnectionLeavesTheLiveOneAlone(t *testing.T) {
	drop := make(chan struct{})
	srv := answeringServer(t, func(conn *websocket.Conn) {
		<-drop
		conn.Close() //nolint:errcheck,gosec
	})
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec
	original := liveConn(tr)
	close(drop)
	waitRetired(t, tr, original)
	deadline := time.Now().Add(5 * time.Second)
	for liveConn(tr) == nil {
		if time.Now().After(deadline) {
			t.Fatal("the transport never reconnected")
		}
		time.Sleep(5 * time.Millisecond)
	}
	live := liveConn(tr)

	tr.retireConn(original)

	if liveConn(tr) != live {
		t.Fatal("retiring the old connection replaced the live one")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := sendOne(ctx, tr, "aaaaaaaa-0000-0000-0000-000000000053"); err != nil {
		t.Fatalf("Send on the live connection: %v", err)
	}
}

// waitFullBuffer waits until the in-flight channel of taskUUID is full, then a
// moment more for the reader to block on the frame after.
func waitFullBuffer(t *testing.T, tr *WSTransport, taskUUID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tr.inflightMu.Lock()
		entry, ok := tr.inflight[taskUUID]
		tr.inflightMu.Unlock()
		if ok && len(entry.ch) == cap(entry.ch) {
			time.Sleep(50 * time.Millisecond)
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("the buffer of task %s never filled", taskUUID)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// TestWSTransport_FailedWriteRetiresTheConnection verifies that a write that
// fails before the reader has noticed anything retires the connection, so the
// request, which never left, goes out on a new one.
func TestWSTransport_FailedWriteRetiresTheConnection(t *testing.T) {
	hold := make(chan struct{})
	srv := answeringServer(t, func(*websocket.Conn) {
		<-hold // keep the first connection open and silent
	})
	defer srv.server.Close()
	defer close(hold)
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec
	closeWrite(t, liveConn(tr))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	results, err := sendOne(ctx, tr, "aaaaaaaa-0000-0000-0000-000000000054")

	if err != nil {
		t.Fatalf("Send after a failed write: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
}

// closeWrite half-closes conn's socket, so writes on it fail while the reader,
// with nothing to read, notices nothing.
func closeWrite(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	tcp, ok := conn.UnderlyingConn().(*net.TCPConn)
	if !ok {
		t.Fatalf("the connection is a %T, want *net.TCPConn", conn.UnderlyingConn())
	}
	if err := tcp.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
}

// TestWSTransport_FailedPingFailsTheRequestInFlight verifies that a ping whose
// write fails retires the connection, so a request waiting on it fails with a
// ConnectionLostError instead of waiting out its deadline, when the reader,
// with nothing to read, would not notice.
func TestWSTransport_FailedPingFailsTheRequestInFlight(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000055"
	hold := make(chan struct{})
	gotTask := make(chan struct{})
	srv := answeringServer(t, func(conn *websocket.Conn) {
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil || strings.Contains(string(msg), taskUUID) {
				break
			}
		}
		close(gotTask)
		<-hold // never answer
	})
	defer srv.server.Close()
	defer close(hold)
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithPingInterval(20*time.Millisecond),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sent := make(chan error, 1)
	go func() {
		_, err := sendOne(ctx, tr, taskUUID)
		sent <- err
	}()
	<-gotTask
	closeWrite(t, liveConn(tr))

	err = <-sent
	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
}

// TestWSTransport_FailedStreamWriteGoesOutOnTheNextConnection verifies that a
// stream whose write fails, so it never left, retires the connection and goes
// out on the next one, as Send does.
func TestWSTransport_FailedStreamWriteGoesOutOnTheNextConnection(t *testing.T) {
	hold := make(chan struct{})
	srv := answeringServer(t, func(*websocket.Conn) {
		<-hold // keep the first connection open and silent
	})
	defer srv.server.Close()
	defer close(hold)
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec
	closeWrite(t, liveConn(tr))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frames := 0
	err = tr.SendStream(ctx, testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: "aaaaaaaa-0000-0000-0000-000000000056",
	}, func(json.RawMessage) (bool, error) {
		frames++
		return true, nil
	})

	if err != nil {
		t.Fatalf("SendStream after a failed write: %v", err)
	}
	if frames != 1 {
		t.Fatalf("expected 1 frame, got %d", frames)
	}
}

// TestWSTransport_StreamWriteCutByADropGoesOutOnTheNextConnection verifies that
// a stream whose write a drop stopped goes out on the next connection, and
// that the ConnectionLostError the drop sent its first attempt is not taken as
// the answer.
func TestWSTransport_StreamWriteCutByADropGoesOutOnTheNextConnection(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-000000000057"
	drop := make(chan struct{})
	srv := answeringServer(t, func(conn *websocket.Conn) {
		<-drop
		conn.Close() //nolint:errcheck,gosec
	})
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec
	original := liveConn(tr)

	// Hold the writer, as a ping being written would, so the stream registers
	// and waits to write while the drop fails what is registered.
	tr.writeMu.Lock()
	streamed := make(chan error, 1)
	go func() {
		streamed <- tr.SendStream(context.Background(), testTask{
			TaskType: testTaskTypeInference,
			TaskUUID: taskUUID,
		}, func(json.RawMessage) (bool, error) {
			return true, nil
		})
	}()
	waitInflight(t, tr, taskUUID)
	close(drop)
	waitRetired(t, tr, original)
	tr.writeMu.Unlock()

	select {
	case err := <-streamed:
		if err != nil {
			t.Fatalf("SendStream whose write the drop cut: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SendStream was still waiting 5s after the drop")
	}
}

// TestWSTransport_TypedFramesToAStoppedStreamKeepTheReaderGoing verifies that
// frames routed by their taskType alone, to a stream that stopped reading with
// its buffer full, leave the reader free for the next request's reply.
func TestWSTransport_TypedFramesToAStoppedStreamKeepTheReaderGoing(t *testing.T) {
	const (
		streamUUID = "aaaaaaaa-0000-0000-0000-000000000058"
		streamType = "typedOnlyStream"
	)
	srv := answeringServer(t, func(conn *websocket.Conn) {
		conn.ReadMessage() //nolint:errcheck,gosec // the stream task
		for range 4 * streamChanBuffer {
			typedOnly := testResultItem{
				TaskType: streamType,
			}
			conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, typedOnly)) //nolint:errcheck,gosec
		}
		answerAll(t, conn)
	})
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	stream := testTask{
		TaskType: streamType,
		TaskUUID: streamUUID,
	}
	err = tr.SendStream(context.Background(), stream, func(json.RawMessage) (bool, error) {
		waitFullBuffer(t, tr, streamUUID)
		return true, nil
	})
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := sendOne(ctx, tr, "aaaaaaaa-0000-0000-0000-000000000059"); err != nil {
		t.Fatalf("Send after a stream of typed frames stopped reading: %v", err)
	}
}

// TestWSTransport_ErrorForEveryoneToAStoppedStreamKeepsTheReaderGoing verifies
// that an error frame naming no task, which goes to every request in flight,
// leaves the reader free when one of them is a stream that stopped reading
// with its buffer full.
func TestWSTransport_ErrorForEveryoneToAStoppedStreamKeepsTheReaderGoing(t *testing.T) {
	const streamUUID = "aaaaaaaa-0000-0000-0000-00000000005a"
	release := make(chan struct{})
	srv := answeringServer(t, func(conn *websocket.Conn) {
		conn.ReadMessage() //nolint:errcheck,gosec // the stream task
		for range streamChanBuffer + 1 {
			frame := testResultItem{
				TaskType: testTaskTypeInference,
				TaskUUID: streamUUID,
			}
			conn.WriteMessage(websocket.TextMessage, makeDataFrame(t, frame)) //nolint:errcheck,gosec
		}
		<-release
		noTask := testErrorEnvelope{
			Errors: []testErrorItem{
				{
					Code:    "someError",
					Message: "no task",
				},
			},
		}
		conn.WriteMessage(websocket.TextMessage, mustMarshal(t, noTask)) //nolint:errcheck,gosec
		answerAll(t, conn)
	})
	defer srv.server.Close()
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default())
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	stream := testTask{
		TaskType: testTaskTypeInference,
		TaskUUID: streamUUID,
	}
	err = tr.SendStream(context.Background(), stream, func(json.RawMessage) (bool, error) {
		waitFullBuffer(t, tr, streamUUID)
		close(release)
		waitDetached(t, tr, streamUUID)
		return true, nil
	})
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := sendOne(ctx, tr, "aaaaaaaa-0000-0000-0000-00000000005b"); err != nil {
		t.Fatalf("Send after an error for everyone met a stream that stopped reading: %v", err)
	}
}

// waitDetached waits until taskUUID is no longer registered as in flight.
func waitDetached(t *testing.T, tr *WSTransport, taskUUID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		tr.inflightMu.Lock()
		_, ok := tr.inflight[taskUUID]
		tr.inflightMu.Unlock()
		if !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s was never detached", taskUUID)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestWSTransport_SendGivesUpAfterMaxUnsentAttempts verifies that a request
// whose write fails on every connection ends with an error after
// maxUnsentAttempts, instead of trying the next connection for good. The test
// makes each write fail by closing the write side of the connection the Send
// is about to write on, while it holds the writer. Each replacement
// connection authenticates only once the test holds the writer again, so the
// retry cannot write first.
func TestWSTransport_SendGivesUpAfterMaxUnsentAttempts(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-00000000005c"
	hold := make(chan struct{})
	authorize := make(chan struct{})
	var (
		connMu    sync.Mutex
		connCount int
	)
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		conn.ReadMessage() //nolint:errcheck,gosec
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()
		// The connections the retries use wait for the test. The one after
		// the last attempt does not, so the transport's Close never waits on
		// its authentication.
		if n > 1 && n <= maxUnsentAttempts {
			select {
			case <-authorize:
			case <-hold:
				return
			}
		}
		conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
		<-hold
	}
	defer srv.server.Close()
	defer close(hold)
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tr.writeMu.Lock()
	sent := make(chan error, 1)
	go func() {
		_, err := sendOne(context.Background(), tr, taskUUID)
		sent <- err
	}()
	for attempt := 1; attempt <= maxUnsentAttempts; attempt++ {
		waitInflight(t, tr, taskUUID)
		conn := liveConn(tr)
		closeWrite(t, conn)
		tr.writeMu.Unlock()
		waitRetired(t, tr, conn)
		tr.writeMu.Lock()
		if attempt < maxUnsentAttempts {
			authorize <- struct{}{}
		}
	}
	tr.writeMu.Unlock()

	select {
	case err := <-sent:
		if err == nil {
			t.Fatal("expected an error once every attempt's write failed")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Send tried the request on more than %d connections", maxUnsentAttempts)
	}
}

// waitInflight waits until taskUUID is registered as in flight.
func waitInflight(t *testing.T, tr *WSTransport, taskUUID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tr.inflightMu.Lock()
		_, ok := tr.inflight[taskUUID]
		tr.inflightMu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s was never registered", taskUUID)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestWSTransport_ReconnectGivesUpAfterMaxAttempts verifies that once every
// reconnect attempt has failed, a Send gets a connection error. The Send in
// flight at the drop has already failed with a ConnectionLostError.
func TestWSTransport_ReconnectGivesUpAfterMaxAttempts(t *testing.T) {
	const taskUUID = "aaaaaaaa-0000-0000-0000-00000000000d"

	var (
		connMu    sync.Mutex
		connCount int
	)
	srv := newWSTestServer(nil)
	srv.handler = func(conn *websocket.Conn) {
		connMu.Lock()
		connCount++
		n := connCount
		connMu.Unlock()

		if n == 1 {
			// First connection: complete auth, receive the task, then drop.
			conn.ReadMessage()                                                   //nolint:errcheck,gosec
			conn.WriteMessage(websocket.TextMessage, authSuccessReply(t, "sid")) //nolint:errcheck,gosec
			conn.ReadMessage()                                                   //nolint:errcheck,gosec // task frame
			conn.Close()                                                         //nolint:errcheck,gosec
			return
		}
		// Subsequent connections: read the auth frame but close without
		// replying so that Connect fails on the auth response read.
		conn.ReadMessage() //nolint:errcheck,gosec
		conn.Close()       //nolint:errcheck,gosec
	}
	defer srv.server.Close()

	const maxAttempts = 2
	tr, err := DialWS(context.Background(), "key", wsURL(srv.server), slog.Default(),
		WithMaxReconnectAttempts(maxAttempts),
		WithReconnectBaseDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer tr.Close() //nolint:errcheck,gosec

	tasks := []any{testTask{TaskType: testTaskTypeInference, TaskUUID: taskUUID}}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err = tr.Send(ctx, tasks)
	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected the in-flight Send to fail with a ConnectionLostError, got %T: %v", err, err)
	}

	_, err = tr.Send(ctx, tasks)
	if err == nil {
		t.Fatal("expected error after reconnect exhaustion, got nil")
	}
	var re *RunwareError
	if !errors.As(err, &re) {
		t.Fatalf("expected *RunwareError, got %T: %v", err, err)
	}
	if re.Code != CodeConnection {
		t.Errorf("expected CodeConnection, got %v", re.Code)
	}
}
