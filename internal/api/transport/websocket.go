package transport

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/runware/runware-cli/internal/agents"
	"github.com/runware/runware-cli/internal/buildinfo"
)

// Compile-time interface check.
var _ Transport = (*WSTransport)(nil)

const (
	wsAuthTaskType        = "authentication"
	wsPingTaskType        = "ping"
	wsGetResponseTaskType = "getResponse"
)

// wsAuthRequest is the authentication handshake payload sent on connect.
// ConnectionSessionUUID is omitted when empty, so a fresh session is started.
type wsAuthRequest struct {
	TaskType              string `json:"taskType"`
	APIKey                string `json:"apiKey"`
	ConnectionSessionUUID string `json:"connectionSessionUUID,omitempty"`
}

// wsHeartbeatRequest is the keepalive payload sent periodically to prevent
// the server from closing an idle connection.
type wsHeartbeatRequest struct {
	TaskType string `json:"taskType"`
	Ping     bool   `json:"ping"`
}

const (
	wsAuthTimeout        = 30 * time.Second
	wsPingInterval       = 30 * time.Second
	wsInactivityTimeout  = 100 * time.Second
	wsReconnectBaseDelay = time.Second
	wsReconnectMaxDelay  = 30 * time.Second
	// wsPollBurstWindow is the idle gap after which a getResponse poll reply is
	// treated as complete. Every result item for one poll arrives in a single
	// frame and is dispatched back-to-back, so a short window reliably captures
	// the whole set while letting "processing" replies (a single item) return
	// promptly. See drainTaskChan and Send's burst handling.
	wsPollBurstWindow = 300 * time.Millisecond
)

// WSOption is a functional option for configuring a WSTransport.
type WSOption func(*WSTransport)

// WithMaxReconnectAttempts sets the maximum number of reconnection attempts
// before the transport gives up and fails the Send calls waiting for it.
// Default is 10.
func WithMaxReconnectAttempts(n int) WSOption {
	return func(t *WSTransport) { t.maxReconnectAttempts = n }
}

// WithPingInterval overrides the keepAlive ping interval. Intended for testing;
// production code should rely on the default (30s).
func WithPingInterval(d time.Duration) WSOption {
	return func(t *WSTransport) { t.pingInterval = d }
}

// WithInactivityTimeout overrides how long a connection may go without inbound
// traffic before keepAlive drops it. Intended for testing; production code
// should rely on the default (100s).
func WithInactivityTimeout(d time.Duration) WSOption {
	return func(t *WSTransport) { t.inactivityTimeout = d }
}

// WithReconnectBaseDelay overrides the base delay between reconnect attempts.
// Intended for testing; production code should rely on the default (1s).
func WithReconnectBaseDelay(d time.Duration) WSOption {
	return func(t *WSTransport) { t.reconnectBaseDelay = d }
}

// WithPollBurstWindow overrides the idle window used to collect a getResponse
// poll reply (see wsPollBurstWindow). Intended for testing; production code
// should rely on the default. Values <= 0 are clamped to wsPollBurstWindow to
// prevent the getResponse path from blocking indefinitely.
func WithPollBurstWindow(d time.Duration) WSOption {
	return func(t *WSTransport) {
		if d <= 0 {
			d = wsPollBurstWindow
		}
		t.pollBurstWindow = d
	}
}

// wsResult carries a single inbound result or an error for an in-flight Send.
type wsResult struct {
	data json.RawMessage
	err  error
}

// taskMeta holds the wire-level fields of an outbound task that the transport
// needs to track. It is used both for JSON decoding and as the in-flight
// registry key.
type taskMeta struct {
	UUID           string `json:"taskUUID"`
	TaskType       string `json:"taskType"`
	NumberResults  int    `json:"numberResults"`
	DeliveryMethod string `json:"deliveryMethod"`
}

// deliveryMethodAsync is the deliveryMethod value for tasks whose results are
// fetched later via getResponse polling rather than pushed on the same call.
const deliveryMethodAsync = "async"

// expected returns the number of results to collect for this task.
// Defaults to 1 when NumberResults is absent or zero.
//
// An async submit is acknowledged with a single frame regardless of
// numberResults; the actual results are delivered later via getResponse
// polling. Waiting for numberResults frames here would block forever, since
// only the one acknowledgment ever arrives on the submit call.
func (m taskMeta) expected() int {
	if m.DeliveryMethod == deliveryMethodAsync {
		return 1
	}
	if m.NumberResults < 1 {
		return 1
	}
	return m.NumberResults
}

// wsAuthData is the shape of the authentication item in the server's auth response.
type wsAuthData struct {
	TaskType              string `json:"taskType"`
	ConnectionSessionUUID string `json:"connectionSessionUUID"`
}

// inflightEntry associates an in-flight Send channel with its task type and
// expected result count so we can support multi-result tasks (numberResults > 1)
// and clean up both lookup maps atomically.
type inflightEntry struct {
	taskType       string
	deliveryMethod string
	ch             chan wsResult
	expected       int           // total results expected
	received       int           // results dispatched so far
	done           chan struct{} // closed when the caller stops reading ch
}

// wsDial is a dial in progress. done is closed when it ends, and gaveUp, set
// before, says it was a reconnect that ran out of attempts.
type wsDial struct {
	done   chan struct{}
	gaveUp bool
}

// WSTransport implements [Transport] over a persistent WebSocket connection.
//
// The first call to Send establishes the connection and authenticates with the API.
// Subsequent calls reuse the same connection.
//
// On connection loss the transport reconnects automatically with exponential
// backoff, for the next Send. A Send still waiting for its reply fails at the
// drop with a ConnectionLostError: the API does not deliver a reply on the
// resumed session, so waiting across the reconnect would wait forever.
//
// Close is terminal — the transport cannot be reused after Close.
type WSTransport struct {
	apiKey               string
	baseURL              string
	userAgent            string
	logger               *slog.Logger
	maxReconnectAttempts int
	pingInterval         time.Duration
	inactivityTimeout    time.Duration
	reconnectBaseDelay   time.Duration
	pollBurstWindow      time.Duration

	// mu guards conn, connCancel, sessionUUID, connected, dialing, and
	// lastActivity. It is never held across a dial or a wait on the network, so
	// a dial that hangs holds up no Send and no Close.
	mu           sync.Mutex
	conn         *websocket.Conn
	connCancel   context.CancelFunc // cancels reader + keepAlive for current conn
	sessionUUID  string             // connectionSessionUUID for session resumption
	connected    bool
	lastActivity time.Time

	// dialing is non-nil while a dial is in progress, backoff included: the
	// reconnect loop's, or a Send's after the loop gave up. Only its owner
	// dials, so no two dials overlap, and Sends wait on it. Publishing a
	// connection ends it in the same step, so a drop of that connection starts
	// a new reconnect however soon it comes. A dial that ends without a
	// connection ends it on its way out.
	dialing *wsDial

	// lifetime is canceled by Close, under mu, which ends any dial in progress.
	// disconnected is its Done channel: it permanently signals all current and
	// future Send callers that the transport is shut down.
	lifetime     context.Context
	endLifetime  context.CancelFunc
	disconnected <-chan struct{}

	// writeMu serialises writes; gorilla requires one concurrent writer.
	writeMu sync.Mutex

	// inflightMu guards both inflight maps.
	//
	// inflight maps taskUUID → inflightEntry.
	// inflightByType maps taskType → []taskUUID (FIFO queue); used to dispatch
	// server frames that carry a taskType but no taskUUID (e.g. ping responses).
	inflightMu     sync.RWMutex
	inflight       map[string]inflightEntry // taskUUID → entry
	inflightByType map[string][]string      // taskType → []taskUUID (FIFO)
}

// NewWSTransport creates a WebSocket transport for the given API key and base URL.
// Connect is deferred until the first Send (or an explicit Connect call).
// DialWS dials a WebSocket connection to the Runware API, performs the
// authentication handshake, and returns a ready-to-use transport.
// opts may be used to override reconnect behavior, ping interval, etc.
func DialWS(ctx context.Context, apiKey, baseURL string, logger *slog.Logger, opts ...WSOption) (*WSTransport, error) {
	if err := checkBaseURL(baseURL, "ws", "wss"); err != nil {
		return nil, err
	}
	ua := buildinfo.UserAgent()
	if agent := agents.Detect(); agent != "" {
		ua += " agent/" + string(agent)
	}
	lifetime, endLifetime := context.WithCancel(context.Background())
	t := &WSTransport{
		apiKey:               apiKey,
		baseURL:              baseURL,
		userAgent:            ua,
		logger:               logger,
		maxReconnectAttempts: 10,
		pingInterval:         wsPingInterval,
		inactivityTimeout:    wsInactivityTimeout,
		reconnectBaseDelay:   wsReconnectBaseDelay,
		pollBurstWindow:      wsPollBurstWindow,
		inflight:             make(map[string]inflightEntry),
		inflightByType:       make(map[string][]string),
		lifetime:             lifetime,
		endLifetime:          endLifetime,
		disconnected:         lifetime.Done(),
	}
	for _, opt := range opts {
		opt(t)
	}
	if err := t.connect(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

// connect dials and authenticates a connection, then makes it the live one. If
// a previous connectionSessionUUID is held, it is sent in the auth request to
// resume the session. The API delivers no earlier reply on it. Only one dial
// runs at a time: DialWS's, or that of whoever set dialing.
func (t *WSTransport) connect(ctx context.Context) error {
	if t.apiKey == "" {
		return ErrNoAPIKey
	}
	t.mu.Lock()
	sessionUUID := t.sessionUUID
	t.mu.Unlock()

	conn, sessionUUID, err := t.dial(ctx, sessionUUID)
	if err != nil {
		// Ending a dial closes its socket, which fails it with a network
		// error. Report what ended it: Close, or the caller canceling, which
		// the CLI reports as an interrupt.
		if t.lifetime.Err() != nil {
			return errDisconnectedByClient()
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return err
	}
	return t.publish(conn, sessionUUID)
}

// dial opens a connection and authenticates on it, holding no lock, and
// returns the connectionSessionUUID the API gave it. It ends early when ctx is
// done or the transport closes: the HTTP upgrade and the auth exchange watch
// only deadlines, so the socket is closed under them.
func (t *WSTransport) dial(ctx context.Context, sessionUUID string) (*websocket.Conn, string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopOnClose := context.AfterFunc(t.lifetime, cancel)
	defer stopOnClose()

	stopAbort := func() bool { return true }
	dialer := websocket.Dialer{
		HandshakeTimeout: websocket.DefaultDialer.HandshakeTimeout,
		NetDialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			var netDialer net.Dialer
			socket, err := netDialer.DialContext(dialCtx, network, addr)
			if err != nil {
				return nil, err
			}
			stopAbort = context.AfterFunc(ctx, func() {
				socket.Close() //nolint:errcheck,gosec
			})
			return socket, nil
		},
	}
	hdr := http.Header{"User-Agent": {t.userAgent}}
	conn, resp, err := dialer.DialContext(ctx, t.baseURL, hdr)
	if resp != nil {
		resp.Body.Close() //nolint:errcheck,gosec
	}
	if err != nil {
		return nil, "", CreateRunwareError(
			"connectionFailed",
			fmt.Sprintf("WebSocket dial failed: %v", err),
			RunwareErrorDetails{},
		)
	}

	// Build auth request, optionally resuming a previous session.
	authTask := wsAuthRequest{
		TaskType:              wsAuthTaskType,
		APIKey:                t.apiKey,
		ConnectionSessionUUID: sessionUUID,
	}
	authBody, err := json.Marshal([]any{authTask})
	if err != nil {
		conn.Close() //nolint:errcheck,gosec
		return nil, "", fmt.Errorf("failed to marshal auth request: %w", err)
	}

	if err := conn.WriteMessage(websocket.TextMessage, authBody); err != nil {
		conn.Close() //nolint:errcheck,gosec
		return nil, "", CreateRunwareError(
			"connectionFailed",
			fmt.Sprintf("failed to send auth request: %v", err),
			RunwareErrorDetails{},
		)
	}

	// Set a read deadline on the auth response so a silent server cannot block
	// Connect indefinitely. Use the context deadline if it is sooner.
	authDeadline := time.Now().Add(wsAuthTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(authDeadline) {
		authDeadline = ctxDeadline
	}
	conn.SetReadDeadline(authDeadline) //nolint:errcheck,gosec

	// Read the auth response synchronously before starting the reader goroutine.
	_, msg, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{}) //nolint:errcheck,gosec // clear deadline for all subsequent reads
	if err != nil {
		conn.Close() //nolint:errcheck,gosec
		return nil, "", CreateRunwareError(
			"connectionFailed",
			fmt.Sprintf("failed to read auth response: %v", err),
			RunwareErrorDetails{},
		)
	}

	if t.logger != nil && t.logger.Enabled(ctx, slog.LevelDebug) {
		t.logger.Debug("ws auth response", "body", string(msg))
	}

	var envelope wsEnvelope
	if err := json.Unmarshal(msg, &envelope); err != nil {
		conn.Close() //nolint:errcheck,gosec
		return nil, "", fmt.Errorf("failed to parse auth response: %w", err)
	}

	// Normalise: if the auth response used a singular "error" shape or another
	// non-standard form, ParseAPIError surfaces it.
	if len(envelope.Errors) == 0 && len(envelope.Data) == 0 {
		if e := ParseAPIError(msg, 0); e.Code != CodeUnknown {
			envelope.Errors = []RunwareError{*e}
		}
	}

	if len(envelope.Errors) > 0 {
		conn.Close() //nolint:errcheck,gosec
		e := envelope.Errors[0]
		return nil, "", &e
	}

	// Extract connectionSessionUUID from the auth data item.
	for _, raw := range envelope.Data {
		var item wsAuthData
		if err := json.Unmarshal(raw, &item); err == nil && item.TaskType == wsAuthTaskType {
			sessionUUID = item.ConnectionSessionUUID
			break
		}
	}

	// Require connectionSessionUUID; without it session resumption is impossible.
	if sessionUUID == "" {
		conn.Close() //nolint:errcheck,gosec
		return nil, "", CreateRunwareError(
			"unrecognizedResponse",
			"authentication succeeded but missing connectionSessionUUID",
			RunwareErrorDetails{},
		)
	}

	// Keep the socket open past this dial, unless ctx ended first and it is
	// already closing.
	if !stopAbort() {
		conn.Close() //nolint:errcheck,gosec
		return nil, "", CreateRunwareError(
			"connectionFailed",
			fmt.Sprintf("WebSocket dial failed: %v", ctx.Err()),
			RunwareErrorDetails{},
		)
	}
	return conn, sessionUUID, nil
}

// publish makes conn the live connection and ends the dial's gate in the same
// step. A connection dialed while Close ran is closed instead: Close ends the
// dial, but can miss one whose auth reply has just arrived.
func (t *WSTransport) publish(conn *websocket.Conn, sessionUUID string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lifetime.Err() != nil {
		closeSocket(conn)
		return errDisconnectedByClient()
	}

	// Create a per-connection context to stop reader and keepAlive when this
	// specific connection is closed or replaced.
	connCtx, connCancel := context.WithCancel(context.Background())
	t.connCancel = connCancel
	t.conn = conn
	t.connected = true
	t.sessionUUID = sessionUUID
	t.lastActivity = time.Now()
	if t.dialing != nil {
		close(t.dialing.done)
		t.dialing = nil
	}

	go t.reader(conn, connCancel)
	go t.keepAlive(connCtx, conn)

	return nil
}

// Close permanently shuts down the WebSocket connection, ends any dial in
// progress, and unblocks all in-flight Send calls. Close is terminal — the
// transport cannot be reused afterwards. Safe to call if DialWS succeeded but
// no Send has been issued yet.
func (t *WSTransport) Close() error {
	t.mu.Lock()
	t.endLifetime()
	conn := t.conn
	connCancel := t.connCancel
	t.connected = false
	t.conn = nil
	t.connCancel = nil
	t.mu.Unlock()

	// Stop per-connection goroutines (reader, keepAlive).
	if connCancel != nil {
		connCancel()
	}
	if conn != nil {
		closeSocket(conn)
	}

	return nil
}

// ensureConnected returns once there is a live connection. It waits for the
// dial in progress, as long as ctx and the transport last, and fails when that
// dial was a reconnect that gave up. Any other dial that ends, it starts over.
// With no dial in progress, as after a reconnect gave up, it dials itself,
// behind a dial of its own that other Sends wait on.
func (t *WSTransport) ensureConnected(ctx context.Context) error {
	for {
		t.mu.Lock()
		if t.lifetime.Err() != nil {
			t.mu.Unlock()
			return errDisconnectedByClient()
		}
		if t.connected {
			t.mu.Unlock()
			return nil
		}
		d := t.dialing
		if d == nil {
			d = &wsDial{
				done: make(chan struct{}),
			}
			t.dialing = d
			t.mu.Unlock()
			err := t.connect(ctx)
			t.endDial(d, false)
			return err
		}
		t.mu.Unlock()

		select {
		case <-d.done:
			if d.gaveUp {
				return CreateRunwareError(
					"connectionFailed",
					"reconnection failed",
					RunwareErrorDetails{},
				)
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-t.disconnected:
			return errDisconnectedByClient()
		}
	}
}

// endDial ends d, waking the Sends that wait on it, unless publishing its
// connection already did.
func (t *WSTransport) endDial(d *wsDial, gaveUp bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dialing == d {
		d.gaveUp = gaveUp
		t.dialing = nil
		close(d.done)
	}
}

// errDisconnectedByClient is the error of a request made or cut short by Close.
func errDisconnectedByClient() error {
	return CreateRunwareError(
		"connectionFailed",
		"WebSocket connection disconnected by client",
		RunwareErrorDetails{},
	)
}

// Send marshals tasks, writes them to the WebSocket connection, and waits for
// all expected results for each task UUID.
//
// If a task carries a "numberResults" field (int > 1), Send collects that many
// result items before returning. All results for all tasks are returned as a
// flat slice in task order. Defaults to 1 result per task if the field is absent.
func (t *WSTransport) Send(ctx context.Context, tasks []any) ([]json.RawMessage, error) {
	if t.apiKey == "" {
		return nil, ErrNoAPIKey
	}

	// Marshal once; also extract task UUIDs, task types, and expected result
	// counts from the same pass.
	body, metas, err := marshalAndExtractTaskMeta(tasks)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	if t.logger != nil && t.logger.Enabled(ctx, slog.LevelDebug) {
		t.logger.Debug("ws send", "body", string(redactTasks(body)))
	}

	localChans := make(map[string]chan wsResult, len(metas))
	done := make(chan struct{})
	defer close(done)

	// Register in-flight channels before writing so the reader can dispatch
	// results immediately after the write completes.
	//
	// Channel buffer: expected + 1. The +1 ensures broadcastErr can always
	// enqueue one error even when all result slots are already full. getResponse
	// polls are collected as a burst (see Send's collection loop and
	// drainTaskChan), so their entry is left open-ended and uses a fixed buffer.
	register := func() {
		t.inflightMu.Lock()
		defer t.inflightMu.Unlock()
		for _, m := range metas {
			if m.UUID == "" {
				continue
			}
			expected := m.expected()
			buffer := expected + 1
			if m.TaskType == wsGetResponseTaskType {
				expected = math.MaxInt
				buffer = streamChanBuffer
			}
			ch := make(chan wsResult, buffer)
			localChans[m.UUID] = ch
			t.inflight[m.UUID] = inflightEntry{
				taskType:       m.TaskType,
				deliveryMethod: m.DeliveryMethod,
				ch:             ch,
				expected:       expected,
				done:           done,
			}
			t.inflightByType[m.TaskType] = append(t.inflightByType[m.TaskType], m.UUID)
		}
	}
	if err := t.writeRequest(ctx, body, localChans, register); err != nil {
		return nil, err
	}

	// Collect all expected results for every task UUID, in task order.
	results := make([]json.RawMessage, 0, len(metas))
	for _, m := range metas {
		if m.UUID == "" {
			continue
		}
		ch := localChans[m.UUID]
		// A getResponse reply delivers every result item for the poll in a single
		// frame, all keyed to the same taskUUID. Collect the whole burst (idle
		// window) rather than a fixed count: a synchronous task pushes exactly
		// numberResults frames, but a poll's item count is variable (one
		// "processing" item, or numberResults "success" items).
		target := m.expected()
		idle := time.Duration(0)
		if m.TaskType == wsGetResponseTaskType {
			target = math.MaxInt
			idle = t.pollBurstWindow
		}
		got, err := t.drainTaskChan(ctx, ch, target, idle, localChans)
		if err != nil {
			return nil, err
		}
		results = append(results, got...)
	}

	return results, nil
}

// writeRequest writes body over the live connection, connecting first when
// there is none, and calls register just before each write to put the request
// in flight. A request that a drop stopped before it left goes out again over
// the next connection: the drop retired the connection between the check and
// the write, or failed the write itself. register makes a new channel for
// each attempt in localChans, so an error a drop sent to the last attempt is
// not read as this request's.
func (t *WSTransport) writeRequest(ctx context.Context, body []byte, localChans map[string]chan wsResult, register func()) error {
	for attempt := 1; ; attempt++ {
		if err := t.ensureConnected(ctx); err != nil {
			return err
		}

		// Capture conn under mu so we have a stable reference for the write.
		t.mu.Lock()
		conn := t.conn
		t.mu.Unlock()
		if conn == nil {
			if attempt < maxUnsentAttempts {
				continue
			}
			return CreateRunwareError(
				"connectionFailed",
				"WebSocket connection is not established",
				RunwareErrorDetails{},
			)
		}

		register()

		// Write the message; serialized with writeMu (gorilla: one concurrent writer).
		t.writeMu.Lock()
		writeErr := conn.WriteMessage(websocket.TextMessage, body)
		t.writeMu.Unlock()
		if writeErr == nil {
			return nil
		}

		// A failed write means the connection is gone, whether or not the
		// reader has noticed yet: retire it, so the next attempt waits for a
		// new one. The request never left whole, so going again cannot run it
		// twice: gorilla writes each frame with one Write, which fails only
		// when not all its bytes reached the socket, so the message's final
		// frame is cut or unsent, and the API acts only on a whole message.
		// It is also not among the requests the retirement fails.
		t.cleanupLocalChans(localChans)
		t.retireConn(conn)
		if attempt < maxUnsentAttempts {
			continue
		}
		return CreateRunwareError(
			"connectionFailed",
			fmt.Sprintf("WebSocket write failed: %v", writeErr),
			RunwareErrorDetails{},
		)
	}
}

// maxUnsentAttempts bounds how many connections Send and SendStream try a
// request on that a drop stopped before it left, so a server that drops every
// connection ends the request with an error instead of a loop. Three covers a
// drop that races the write and one more on the connection after it.
const maxUnsentAttempts = 3

// streamChanBuffer is the result-channel buffer for SendStream entries. The
// reader blocks when it fills; stream consumers are expected to drain quickly.
const streamChanBuffer = 16

// Compile-time interface check.
var _ StreamSender = (*WSTransport)(nil)

// SendStream implements [StreamSender]: it transmits a single task and
// dispatches every result frame received for its taskUUID to onFrame, until
// onFrame reports done or returns an error, the context is canceled, or the
// transport shuts down. API error frames for the task are returned as Go
// errors. A drop fails it with a ConnectionLostError, like Send, and a request
// that a drop stopped before it left goes out on the next connection.
func (t *WSTransport) SendStream(ctx context.Context, task any, onFrame func(frame json.RawMessage) (done bool, err error)) error {
	if t.apiKey == "" {
		return ErrNoAPIKey
	}

	body, metas, err := marshalAndExtractTaskMeta([]any{task})
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}
	if len(metas) != 1 {
		return fmt.Errorf("streaming task must carry a taskUUID")
	}
	meta := metas[0]

	if t.logger != nil && t.logger.Enabled(ctx, slog.LevelDebug) {
		t.logger.Debug("ws send", "body", string(redactTasks(body)))
	}

	localChans := make(map[string]chan wsResult, 1)
	done := make(chan struct{})
	defer close(done)
	defer t.cleanupLocalChans(localChans)

	// Register an open-ended in-flight entry before writing: expected is never
	// reached, so the reader keeps dispatching frames for this UUID until we
	// deregister on return.
	var ch chan wsResult
	register := func() {
		ch = make(chan wsResult, streamChanBuffer)
		localChans[meta.UUID] = ch
		t.inflightMu.Lock()
		defer t.inflightMu.Unlock()
		t.inflight[meta.UUID] = inflightEntry{
			taskType:       meta.TaskType,
			deliveryMethod: meta.DeliveryMethod,
			ch:             ch,
			expected:       math.MaxInt,
			done:           done,
		}
		t.inflightByType[meta.TaskType] = append(t.inflightByType[meta.TaskType], meta.UUID)
	}
	if err := t.writeRequest(ctx, body, localChans, register); err != nil {
		return err
	}

	for {
		select {
		case r, ok := <-ch:
			if !ok {
				return CreateRunwareError(
					"connectionFailed",
					"WebSocket connection closed while waiting for response",
					RunwareErrorDetails{},
				)
			}
			if r.err != nil {
				return r.err
			}
			done, err := onFrame(r.data)
			if err != nil || done {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-t.disconnected:
			return CreateRunwareError(
				"connectionFailed",
				"WebSocket connection disconnected by client",
				RunwareErrorDetails{},
			)
		}
	}
}

// drainTaskChan reads results from ch, returning them in order. It stops once n
// results have been read, or — when idle > 0 — once no further result arrives
// within idle of the previous one (a complete response burst). The idle timer
// is armed only after the first result, so an arbitrarily long wait for the
// reply itself is never cut short. idle <= 0 disables the idle path, giving a
// strict wait for exactly n results.
//
// It returns early with an error on context cancellation, client disconnect,
// channel close, or a server-side error result. Because an open-ended entry
// (n == math.MaxInt) is never removed by the dispatcher, the in-flight entry is
// cleaned up here on every return.
func (t *WSTransport) drainTaskChan(ctx context.Context, ch chan wsResult, n int, idle time.Duration, localChans map[string]chan wsResult) ([]json.RawMessage, error) {
	capacity := n
	if capacity == math.MaxInt {
		capacity = 0
	}
	results := make([]json.RawMessage, 0, capacity)
	var idleTimer *time.Timer
	var idleC <-chan time.Time
	stopIdle := func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
	}

	for len(results) < n {
		select {
		case r, ok := <-ch:
			if !ok {
				stopIdle()
				t.cleanupLocalChans(localChans)
				return nil, CreateRunwareError(
					"connectionFailed",
					"WebSocket connection closed while waiting for response",
					RunwareErrorDetails{},
				)
			}
			if r.err != nil {
				stopIdle()
				t.cleanupLocalChans(localChans)
				return nil, r.err
			}
			results = append(results, r.data)
			if idle > 0 {
				if idleTimer == nil {
					idleTimer = time.NewTimer(idle)
				} else {
					if !idleTimer.Stop() {
						select {
						case <-idleTimer.C:
						default:
						}
					}
					idleTimer.Reset(idle)
				}
				idleC = idleTimer.C
			}
		case <-idleC:
			// No further result within the idle window: the burst is complete.
			// Only an open-ended (burst) entry reaches here, and it is never
			// removed by the dispatcher, so clean up just this entry — not the
			// sibling tasks sharing localChans in a multi-task Send.
			t.cleanupChan(ch)
			return results, nil
		case <-ctx.Done():
			stopIdle()
			t.cleanupLocalChans(localChans)
			return nil, ctx.Err()
		case <-t.disconnected:
			stopIdle()
			t.cleanupLocalChans(localChans)
			return nil, CreateRunwareError(
				"connectionFailed",
				"WebSocket connection disconnected by client",
				RunwareErrorDetails{},
			)
		}
	}
	// Count target reached. A finite-count entry is removed by the dispatcher
	// once all expected results arrive, so no cleanup is needed here.
	stopIdle()
	return results, nil
}

// cleanupLocalChans removes all entries whose channel matches a local Send
// channel from the inflight maps. Called on write failure or context cancel.
func (t *WSTransport) cleanupLocalChans(localChans map[string]chan wsResult) {
	t.inflightMu.Lock()
	defer t.inflightMu.Unlock()

	for uuid, entry := range t.inflight {
		if ch, ok := localChans[uuid]; ok && entry.ch == ch {
			removeFromTypeQueue(t.inflightByType, entry.taskType, uuid)
			delete(t.inflight, uuid)
		}
	}
}

// cleanupChan removes the single in-flight entry whose channel is ch. Used to
// retire an open-ended (burst) entry once its response burst is complete,
// without touching sibling tasks that share the same Send's localChans map.
func (t *WSTransport) cleanupChan(ch chan wsResult) {
	t.inflightMu.Lock()
	defer t.inflightMu.Unlock()

	for uuid, entry := range t.inflight {
		if entry.ch == ch {
			removeFromTypeQueue(t.inflightByType, entry.taskType, uuid)
			delete(t.inflight, uuid)
			return
		}
	}
}

// reader is the background goroutine that reads all inbound WebSocket frames
// and dispatches each result item to the appropriate in-flight Send call.
// conn is passed by value so the goroutine holds its own reference.
// connCancel is called (via defer) when the reader exits, stopping keepAlive.
func (t *WSTransport) reader(conn *websocket.Conn, connCancel context.CancelFunc) {
	defer connCancel()

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			t.retireConn(conn)
			return
		}

		// Update inactivity tracking.
		t.mu.Lock()
		t.lastActivity = time.Now()
		t.mu.Unlock()

		if t.logger != nil {
			t.logger.Debug("ws recv", "body", string(msg))
		}

		var envelope wsEnvelope
		if err := json.Unmarshal(msg, &envelope); err != nil {
			if t.logger != nil {
				t.logger.Debug("ws recv: failed to parse frame", "err", err, "body", string(msg))
			}
			continue
		}

		// Normalise: if no standard errors or data were found, try ParseAPIError
		// for the singular "error" shape and other non-standard forms.
		if len(envelope.Errors) == 0 && len(envelope.Data) == 0 {
			if e := ParseAPIError(msg, 0); e.Code != CodeUnknown {
				envelope.Errors = []RunwareError{*e}
			}
		}

		// Dispatch error items.
		for i := range envelope.Errors {
			e := &envelope.Errors[i]
			if e.TaskUUID != "" {
				t.dispatchByUUID(e.TaskUUID, wsResult{err: e})
			} else {
				t.broadcastErr(e)
			}
		}

		// Dispatch data items. Try UUID first; fall back to task type for
		// server frames that omit taskUUID (e.g. ping responses).
		for _, raw := range envelope.Data {
			var frame taskMeta
			if err := json.Unmarshal(raw, &frame); err != nil {
				continue
			}
			switch {
			case frame.UUID != "":
				t.dispatchByUUID(frame.UUID, wsResult{data: raw})
			case frame.TaskType != "":
				t.dispatchByType(frame.TaskType, wsResult{data: raw})
				// else: malformed frame, silently drop
			}
		}
	}
}

// keepAlive sends periodic pings over conn to prevent the server from dropping
// an idle connection, and triggers a reconnect if no inbound activity has been
// seen for t.inactivityTimeout. It exits when ctx is canceled.
func (t *WSTransport) keepAlive(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(t.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.disconnected:
			return
		case <-ticker.C:
			ping, _ := json.Marshal([]any{wsHeartbeatRequest{TaskType: wsPingTaskType, Ping: true}}) //nolint:errcheck
			t.writeMu.Lock()
			writeErr := conn.WriteMessage(websocket.TextMessage, ping)
			t.writeMu.Unlock()
			if writeErr != nil {
				// The connection is gone, and the reader may not notice: a
				// connection whose writes fail can still block reads. With this
				// loop ended, nothing else checks it, so retire it here.
				t.retireConn(conn)
				return
			}

			t.mu.Lock()
			idle := time.Since(t.lastActivity)
			t.mu.Unlock()

			// No dial is in progress while conn is live, and once Close or a
			// drop has replaced it, retiring it does nothing.
			if idle > t.inactivityTimeout {
				if t.logger != nil {
					t.logger.Debug("ws keepAlive: inactivity timeout, triggering reconnect", "idle", idle)
				}
				t.retireConn(conn)
				return
			}
		}
	}
}

// reconnectLoop attempts to re-establish the WebSocket connection with
// exponential backoff and jitter, for the requests sent after the drop. Each
// loop counts its own attempts. It owns d: publishing the connection it dials
// ends d, and so does the loop's exit when it ends without one.
func (t *WSTransport) reconnectLoop(d *wsDial) {
	gaveUp := false
	defer func() { t.endDial(d, gaveUp) }()

	maxAttempts := t.maxReconnectAttempts
	baseDelay := t.reconnectBaseDelay
	for attempt := 1; ; attempt++ {
		if t.lifetime.Err() != nil {
			return
		}
		if attempt > maxAttempts {
			if t.logger != nil {
				t.logger.Debug("ws reconnect: giving up", "attempts", attempt-1, "max", maxAttempts)
			}
			t.broadcastErr(CreateRunwareError(
				"connectionFailed",
				fmt.Sprintf("permanently disconnected after %d reconnect attempt(s)", attempt-1),
				RunwareErrorDetails{},
			))
			gaveUp = true
			return
		}

		base := float64(baseDelay) * math.Pow(2, float64(attempt-1))
		jitter := rand.Float64() * float64(baseDelay) //nolint:gosec
		delay := time.Duration(math.Min(base+jitter, float64(wsReconnectMaxDelay)))

		if t.logger != nil {
			t.logger.Debug("ws reconnect: waiting before attempt",
				"attempt", attempt, "max", maxAttempts, "delay", delay.Round(time.Millisecond))
		}

		select {
		case <-time.After(delay):
		case <-t.disconnected:
			return
		}

		if err := t.connect(context.Background()); err != nil { //nolint:contextcheck
			if t.logger != nil {
				t.logger.Debug("ws reconnect: attempt failed", "attempt", attempt, "err", err)
			}
			continue
		}

		if t.logger != nil {
			t.logger.Debug("ws reconnect: reconnected", "attempt", attempt)
		}
		return
	}
}

// dispatchByUUID sends r to the in-flight channel registered for uuid.
// The entry is removed from both lookup maps only when all expected results
// have been received, supporting multi-result tasks (numberResults > 1).
// On error delivery the entry is always removed immediately.
func (t *WSTransport) dispatchByUUID(uuid string, r wsResult) {
	t.inflightMu.Lock()
	entry, ok := t.inflight[uuid]
	if ok {
		entry.received++
		done := entry.received >= entry.expected || r.err != nil
		if done {
			delete(t.inflight, uuid)
			removeFromTypeQueue(t.inflightByType, entry.taskType, uuid)
		} else {
			t.inflight[uuid] = entry
		}
	}
	t.inflightMu.Unlock()

	if ok {
		deliver(entry, r)
	} else if t.logger != nil {
		t.logger.Debug("ws recv: no inflight entry for UUID", "uuid", uuid)
	}
}

// dispatchByType dequeues the oldest in-flight request of the given task type
// (FIFO) and sends r to its channel. The entry is removed only when all
// expected results have been received.
func (t *WSTransport) dispatchByType(taskType string, r wsResult) {
	t.inflightMu.Lock()
	queue := t.inflightByType[taskType]
	if len(queue) == 0 {
		t.inflightMu.Unlock()
		return
	}
	uuid := queue[0]
	entry := t.inflight[uuid]
	entry.received++
	done := entry.received >= entry.expected || r.err != nil
	if done {
		if len(queue) == 1 {
			delete(t.inflightByType, taskType)
		} else {
			t.inflightByType[taskType] = queue[1:]
		}
		delete(t.inflight, uuid)
	} else {
		// Keep the UUID at the front of the queue and update received count.
		t.inflight[uuid] = entry
	}
	t.inflightMu.Unlock()
	deliver(entry, r)
}

// deliver sends r to entry's caller, or drops it once the caller has stopped
// reading, so a caller that stopped early, such as a stream callback that
// returned, never blocks the reader.
func deliver(entry inflightEntry, r wsResult) {
	select {
	case entry.ch <- r:
	case <-entry.done:
	}
}

// broadcastErr detaches every request in flight, then sends err to each one
// that is still waiting.
func (t *WSTransport) broadcastErr(err error) {
	for _, entry := range t.detachInflight() {
		deliver(entry, wsResult{err: err})
	}
}

// retireConn ends conn's time as the live connection, if it still is. It marks
// the transport disconnected and publishes the reconnect gate in one step, so no
// Send connects around the backoff, and detaches every request waiting for a
// reply before the reconnect can admit new ones: the API does not deliver those
// replies on the resumed session, so each fails. A conn Close has already taken
// is no longer the live one, so Close's waiters are left to Close.
func (t *WSTransport) retireConn(conn *websocket.Conn) {
	t.mu.Lock()
	if t.conn != conn {
		t.mu.Unlock()
		return
	}
	t.connected = false
	t.conn = nil
	t.connCancel = nil
	var reconnect *wsDial
	if t.dialing == nil {
		reconnect = &wsDial{
			done: make(chan struct{}),
		}
		t.dialing = reconnect
	}
	// Closed before the requests in flight are detached: a Send that captured
	// conn and registers after the detach then fails its write and goes again,
	// instead of writing to a connection no reader answers for. Detached under
	// mu, which the reconnect needs, so no request of the next connection can be
	// among them, whatever order the rest runs in.
	closeSocket(conn)
	lost := t.detachInflight()
	t.mu.Unlock()

	if reconnect != nil {
		go t.reconnectLoop(reconnect) //nolint:contextcheck
	}
	failLost(lost)
}

// closeSocket closes conn's network socket at once. Closing a TLS connection
// sends a close_notify first, which waits up to 5s when the peer has stopped
// reading and the send buffer is full. A connection being dropped needs none.
func closeSocket(conn *websocket.Conn) {
	socket := conn.NetConn()
	if tlsConn, ok := socket.(*tls.Conn); ok {
		socket = tlsConn.NetConn()
	}
	socket.Close() //nolint:errcheck,gosec
}

// detachInflight empties both lookup maps and returns the entries they held.
func (t *WSTransport) detachInflight() map[string]inflightEntry {
	t.inflightMu.Lock()
	defer t.inflightMu.Unlock()
	entries := t.inflight
	t.inflight = make(map[string]inflightEntry)
	t.inflightByType = make(map[string][]string)
	return entries
}

// failLost fails each detached request with its own taskUUID. A request whose
// buffer is full of frames it has not read gets the error from a goroutine of
// its own, which gives up once the caller stops reading, such as a stream
// callback that returned early, so no caller holds up the other requests or the
// retiring reader, and none leaves a goroutine behind.
func failLost(entries map[string]inflightEntry) {
	for taskUUID, entry := range entries {
		r := wsResult{
			err: &ConnectionLostError{
				TaskUUID:       taskUUID,
				TaskType:       entry.taskType,
				DeliveryMethod: entry.deliveryMethod,
			},
		}
		select {
		case entry.ch <- r:
		default:
			go func() {
				select {
				case entry.ch <- r:
				case <-entry.done:
				}
			}()
		}
	}
}

// removeFromTypeQueue removes the first occurrence of uuid from
// inflightByType[taskType], deleting the key when the slice becomes empty.
func removeFromTypeQueue(m map[string][]string, taskType, uuid string) {
	queue := m[taskType]
	for i, u := range queue {
		if u != uuid {
			continue
		}

		if len(queue) == 1 {
			delete(m, taskType)
		} else {
			m[taskType] = append(queue[:i], queue[i+1:]...)
		}
		return
	}
}

// wsEnvelope is the JSON shape of every server-to-client WebSocket frame.
type wsEnvelope struct {
	Data   []json.RawMessage `json:"data"`
	Errors []RunwareError    `json:"errors,omitempty"`
}

// marshalAndExtractTaskMeta marshals tasks to JSON and returns the raw bytes
// alongside the UUID, task type, and expected result count of each task (in the
// same order). Tasks without a taskUUID are skipped (empty uuid in taskMeta).
func marshalAndExtractTaskMeta(tasks []any) ([]byte, []taskMeta, error) {
	body, err := json.Marshal(tasks)
	if err != nil {
		return nil, nil, err
	}

	var rawTasks []json.RawMessage
	if err := json.Unmarshal(body, &rawTasks); err != nil {
		return nil, nil, err
	}

	metas := make([]taskMeta, 0, len(rawTasks))
	for _, raw := range rawTasks {
		var m taskMeta
		if err := json.Unmarshal(raw, &m); err == nil && m.UUID != "" {
			metas = append(metas, m)
		}
	}
	return body, metas, nil
}

// redactTasks returns body with any "apiKey" field in each task object replaced
// by "[redacted]". Returns the original bytes unchanged on any parse error.
func redactTasks(body []byte) []byte {
	var tasks []json.RawMessage
	if err := json.Unmarshal(body, &tasks); err != nil {
		return body
	}
	changed := false
	for i, raw := range tasks {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		if _, ok := m["apiKey"]; ok {
			m["apiKey"] = json.RawMessage(`"[redacted]"`)
			b, err := json.Marshal(m)
			if err == nil {
				tasks[i] = b
				changed = true
			}
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(tasks)
	if err != nil {
		return body
	}
	return out
}
