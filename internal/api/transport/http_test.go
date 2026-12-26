package transport

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestHTTPTransport_BrokenResponseBodyIsConnectionError(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "body stalls until timeout",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			},
		},
		{
			name: "connection closes before body is complete",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"data":`)) //nolint:errcheck,gosec
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithTimeout(50*time.Millisecond))
			if err != nil {
				t.Fatalf("dial: %v", err)
			}

			_, err = tr.Send(context.Background(), []any{map[string]string{"taskType": "ping"}})

			if err == nil {
				t.Fatal("expected an error reading the body, got nil")
			}
			if !IsConnectionError(err) {
				t.Errorf("IsConnectionError(%v) = false, want true", err)
			}
		})
	}
}

func TestDialHTTP_DefaultTimeoutOutlastsServerSyncWait(t *testing.T) {
	tr, err := DialHTTP(context.Background(), "key", "https://api.example.com", slog.Default())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if tr.httpClient.Timeout <= 120*time.Second {
		t.Errorf("default timeout %s does not outlast the server's 120s sync wait", tr.httpClient.Timeout)
	}
}

const lostTaskUUID = "aaaaaaaa-0000-0000-0000-000000000040"

// wireTask is a task with the fields the transport reads.
type wireTask struct {
	TaskType       string `json:"taskType"`
	TaskUUID       string `json:"taskUUID"`
	DeliveryMethod string `json:"deliveryMethod,omitempty"`
	Model          string `json:"model,omitempty"`
	PositivePrompt string `json:"positivePrompt,omitempty"`
}

// lostTask is a sync inference task whose reply the tests below lose.
func lostTask() []any {
	return []any{wireTask{
		TaskType:       "imageInference",
		TaskUUID:       lostTaskUUID,
		DeliveryMethod: "sync",
		Model:          "runware:101@1",
	}}
}

func sendLost(ctx context.Context, t *testing.T, handler http.HandlerFunc) error {
	t.Helper()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, err = tr.Send(ctx, lostTask())
	return err
}

// TestHTTPTransport_GatewayPageNamesItsStatus: a reply that is not an API
// reply, such as a gateway's error page, comes back as an UnreadableReplyError
// with its status, which tells a server failure from a refusal.
func TestHTTPTransport_GatewayPageNamesItsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html>Bad Gateway</html>") //nolint:errcheck,gosec
	}))
	defer srv.Close()
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_, err = tr.Send(context.Background(), lostTask())

	bad, ok := errors.AsType[*UnreadableReplyError](err)
	if !ok || bad.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected an UnreadableReplyError with status 502, got %v", err)
	}
	if !strings.Contains(err.Error(), "failed to parse response (HTTP 502)") {
		t.Errorf("error %q lost its text", err)
	}
}

// TestHTTPTransport_ReplyLostAfterTheRequestWasSent: a request sent in full
// whose connection then drops may have run, so it fails with a
// ConnectionLostError naming its task.
func TestHTTPTransport_ReplyLostAfterTheRequestWasSent(t *testing.T) {
	err := sendLost(context.Background(), t, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		conn, _, hijackErr := w.(http.Hijacker).Hijack()
		if hijackErr != nil {
			t.Errorf("hijack: %v", hijackErr)
			return
		}
		conn.Close() //nolint:errcheck,gosec
	})

	lost, ok := errors.AsType[*ConnectionLostError](err)
	if !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
	if lost.TaskUUID != lostTaskUUID || lost.TaskType != "imageInference" || lost.DeliveryMethod != "sync" {
		t.Errorf("ConnectionLostError names %s %s %s, want sync imageInference %s", lost.DeliveryMethod, lost.TaskType, lost.TaskUUID, lostTaskUUID)
	}
	if !lost.OverHTTP {
		t.Error("ConnectionLostError does not say the reply was lost over HTTP")
	}
}

// TestHTTPTransport_BodyCutAfterTheRequestWasSent: a reply cut while its body
// is read is lost too.
func TestHTTPTransport_BodyCutAfterTheRequestWasSent(t *testing.T) {
	err := sendLost(context.Background(), t, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"data":`)) //nolint:errcheck,gosec
	})

	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
}

// TestHTTPTransport_RequestThatNeverLeftKeepsItsError: a request whose
// connection could not be opened never reached the API.
func TestHTTPTransport_RequestThatNeverLeftKeepsItsError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	tr, err := DialHTTP(context.Background(), "key", url, slog.Default(), WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_, err = tr.Send(context.Background(), lostTask())

	if err == nil {
		t.Fatal("expected an error from a closed server")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a request that never left reported a lost reply: %v", err)
	}
	if !IsConnectionError(err) {
		t.Errorf("IsConnectionError(%v) = false, want true", err)
	}
}

// TestHTTPTransport_CanceledRequestKeepsItsError: a request the caller stopped
// waiting for is the caller's choice, not a lost reply.
func TestHTTPTransport_CanceledRequestKeepsItsError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := sendLost(ctx, t, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		cancel()
		<-r.Context().Done()
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a canceled request reported a lost reply: %v", err)
	}
}

// TestHTTPTransport_RequestCutWhileBeingSentKeepsItsError: a request whose
// connection drops before it is written in full never reached the API whole, so
// it keeps its own error.
func TestHTTPTransport_RequestCutWhileBeingSentKeepsItsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		conn.Close() //nolint:errcheck,gosec // before the body is read
	}))
	defer srv.Close()
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithTimeout(10*time.Second))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// Far more than the socket buffers hold, so the write fails part way.
	tasks := []any{wireTask{
		TaskType:       "imageInference",
		TaskUUID:       lostTaskUUID,
		Model:          "runware:101@1",
		PositivePrompt: strings.Repeat("a", 32<<20),
	}}

	_, err = tr.Send(context.Background(), tasks)

	if err == nil {
		t.Fatal("expected an error from a connection closed during the write")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a request cut while being sent reported a lost reply: %v", err)
	}
}

// refusingWriteConn accepts no byte: every write fails as on a reset
// connection, so nothing of the request reaches the server.
type refusingWriteConn struct {
	net.Conn
}

func (c *refusingWriteConn) Write([]byte) (int, error) {
	return 0, &net.OpError{
		Op:  "write",
		Net: "tcp",
		Err: syscall.ECONNRESET,
	}
}

// TestHTTPTransport_RequestNeverFlushedKeepsItsError: on HTTP/1.1 WroteRequest
// fires once the request is buffered, so a request whose flush fails must keep
// its write error rather than report a lost reply.
func TestHTTPTransport_RequestNeverFlushedKeepsItsError(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return &refusingWriteConn{Conn: conn}, nil
			},
		},
	}
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithHTTPClient(client))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_, err = tr.Send(context.Background(), lostTask())

	if err == nil {
		t.Fatal("expected the write error")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a request of which no byte left reported a lost reply: %v", err)
	}
	if hits.Load() != 0 {
		t.Errorf("the server saw %d requests, want none", hits.Load())
	}
}

// TestHTTPTransport_LostReplyKeepsItsCause: a lost reply still says what lost
// it, such as a timeout.
func TestHTTPTransport_LostReplyKeepsItsCause(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		<-r.Context().Done()
	}))
	defer srv.Close()
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithTimeout(200*time.Millisecond))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_, err = tr.Send(context.Background(), lostTask())

	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Client.Timeout") {
		t.Errorf("error %q lost its cause, the client timeout", err)
	}
}

// rawReply answers with head and body written straight to the connection,
// which it then closes, so the body is framed by the close alone.
func rawReply(t *testing.T, head, body string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		buf.WriteString(head + "\r\n\r\n" + body) //nolint:errcheck,gosec
		buf.Flush()                               //nolint:errcheck,gosec
		conn.Close()                              //nolint:errcheck,gosec
	}
}

// TestHTTPTransport_CloseFramedReplyCutIsLost: a reply framed by the
// connection closing reads without an error when the connection drops, so a
// body that stops mid-JSON is a lost reply too.
func TestHTTPTransport_CloseFramedReplyCutIsLost(t *testing.T) {
	head := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close"

	err := sendLost(context.Background(), t, rawReply(t, head, `{"data":[{"taskType":"imageInference"`))

	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
}

// TestHTTPTransport_ReplyThatIsNotJSONKeepsItsError: a whole reply that is not
// JSON, such as a page a proxy answers with, was not cut, so it keeps its
// error. Its status is a success, so only the body tells.
func TestHTTPTransport_ReplyThatIsNotJSONKeepsItsError(t *testing.T) {
	head := "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nConnection: close"

	err := sendLost(context.Background(), t, rawReply(t, head, "<html>bad gateway</html>"))

	if err == nil {
		t.Fatal("expected a parse error")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a complete non-JSON reply reported a lost reply: %v", err)
	}
}

// toggleConn fails every write once failWrites is set.
type toggleConn struct {
	net.Conn
	failWrites *atomic.Bool
}

func (c *toggleConn) Write(p []byte) (int, error) {
	if c.failWrites.Load() {
		return 0, &net.OpError{
			Op:  "write",
			Net: "tcp",
			Err: syscall.ECONNRESET,
		}
	}
	return c.Conn.Write(p)
}

// TestHTTPTransport_RetriedAttemptStartsUnsent: net/http tries a request again
// on a new connection when a reused one fails, so an earlier attempt that
// buffered the request does not make a later one that never connected count as
// sent.
func TestHTTPTransport_RetriedAttemptStartsUnsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[]}`)) //nolint:errcheck,gosec
	}))
	defer srv.Close()
	var failWrites, failDials atomic.Bool
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if failDials.Load() {
					return nil, &net.OpError{
						Op:  "dial",
						Net: "tcp",
						Err: syscall.ECONNREFUSED,
					}
				}
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return &toggleConn{
					Conn:       conn,
					failWrites: &failWrites,
				}, nil
			},
		},
	}
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithHTTPClient(client))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := tr.Send(context.Background(), lostTask()); err != nil {
		t.Fatalf("first send: %v", err)
	}
	failWrites.Store(true)
	failDials.Store(true)

	_, err = tr.Send(context.Background(), lostTask())

	if err == nil {
		t.Fatal("expected the dial error")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a request that never left reported a lost reply: %v", err)
	}
}

// TestHTTPTransport_ResetAfterTheRequestWasSentIsLost: a connection reset while
// the reply is awaited fails on a read, after the request was written, so the
// reply is lost.
func TestHTTPTransport_ResetAfterTheRequestWasSentIsLost(t *testing.T) {
	err := sendLost(context.Background(), t, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		conn, _, hijackErr := w.(http.Hijacker).Hijack()
		if hijackErr != nil {
			t.Errorf("hijack: %v", hijackErr)
			return
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			tcp.SetLinger(0) //nolint:errcheck,gosec // close with a reset
		}
		conn.Close() //nolint:errcheck,gosec
	})

	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
}

// TestHTTPTransport_CloseFramedReplyCutAfterTheHeadersIsLost: a close-framed
// reply whose connection drops right after the headers has an empty body.
func TestHTTPTransport_CloseFramedReplyCutAfterTheHeadersIsLost(t *testing.T) {
	head := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close"

	err := sendLost(context.Background(), t, rawReply(t, head, ""))

	if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
		t.Fatalf("expected a ConnectionLostError, got %v", err)
	}
}

// TestHTTPTransport_EmptyReplyWithALengthKeepsItsError: a reply whose length
// says it is empty arrived whole, so it is no lost reply.
func TestHTTPTransport_EmptyReplyWithALengthKeepsItsError(t *testing.T) {
	head := "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close"

	err := sendLost(context.Background(), t, rawReply(t, head, ""))

	if err == nil {
		t.Fatal("expected an error for an empty reply")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a complete empty reply reported a lost reply: %v", err)
	}
}

// TestHTTPTransport_WholeChunkedReplyKeepsItsError: a chunked reply that
// arrived whole is no lost reply, even when its JSON is not whole.
func TestHTTPTransport_WholeChunkedReplyKeepsItsError(t *testing.T) {
	head := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\nConnection: close"
	body := "9\r\n{\"data\":[\r\n0\r\n\r\n"

	err := sendLost(context.Background(), t, rawReply(t, head, body))

	if err == nil {
		t.Fatal("expected a parse error")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a whole chunked reply reported a lost reply: %v", err)
	}
}

// TestHTTPTransport_WholeHTTP2ReplyKeepsItsError: an HTTP/2 reply without a
// length arrived whole when it ended without an error.
func TestHTTPTransport_WholeHTTP2ReplyKeepsItsError(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_, err = tr.Send(context.Background(), lostTask())

	if err == nil {
		t.Fatal("expected a parse error")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a whole HTTP/2 reply reported a lost reply: %v", err)
	}
}

// TestHTTPTransport_WholeGzipReplyKeepsItsError: net/http drops the length of a
// gzip reply it decompresses, which did not make it close-framed.
func TestHTTPTransport_WholeGzipReplyKeepsItsError(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Close() //nolint:errcheck,gosec
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(gz.Len()))
		w.WriteHeader(http.StatusOK)
		w.Write(gz.Bytes()) //nolint:errcheck,gosec
	}))
	defer srv.Close()
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_, err = tr.Send(context.Background(), lostTask())

	if err == nil {
		t.Fatal("expected a parse error")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a whole gzip reply reported a lost reply: %v", err)
	}
}

// cutReplyCase is a reply that ends early, served by handler, over HTTP/2
// when http2 is set. status, when set, is the status its error must name.
type cutReplyCase struct {
	name    string
	status  int
	http2   bool
	handler func(t *testing.T) http.HandlerFunc
}

// dialCut serves tc and returns a transport that talks to it.
func dialCut(t *testing.T, tc cutReplyCase) *HTTPTransport {
	t.Helper()
	srv := httptest.NewUnstartedServer(tc.handler(t))
	if tc.http2 {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.Timeout = 5 * time.Second
	tr, err := DialHTTP(context.Background(), "key", srv.URL, slog.Default(), WithHTTPClient(client))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return tr
}

// droppedBeforeTheReply reads the request and closes the connection with no
// reply at all.
func droppedBeforeTheReply(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) //nolint:errcheck,gosec
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		conn.Close() //nolint:errcheck,gosec
	}
}

// lengthFramedCut answers status with a body cut short of its length, which
// fails in ReadAll.
func lengthFramedCut(status int) func(t *testing.T) http.HandlerFunc {
	return func(*testing.T) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body) //nolint:errcheck,gosec
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(status)
			w.Write([]byte(`{"errors":[`)) //nolint:errcheck,gosec
		}
	}
}

// resetHTTP2Stream answers status over HTTP/2, then resets the stream partway
// through the body, which fails ReadAll with an error that is no net.Error.
func resetHTTP2Stream(status int) func(t *testing.T) http.HandlerFunc {
	return func(t *testing.T) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor != 2 {
				t.Errorf("served over HTTP/%d, want HTTP/2", r.ProtoMajor)
			}
			io.ReadAll(r.Body) //nolint:errcheck,gosec
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			w.Write([]byte(`{"data":[`)) //nolint:errcheck,gosec
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}
}

// closeFramedCut answers status with a body that stops mid-JSON, framed by the
// connection closing.
func closeFramedCut(status int) func(t *testing.T) http.HandlerFunc {
	return func(t *testing.T) http.HandlerFunc {
		head := fmt.Sprintf("HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nConnection: close", status, http.StatusText(status))
		return rawReply(t, head, `{"errors":[{"code":`)
	}
}

// lastSuccessStatus is the highest 2xx status.
const lastSuccessStatus = 299

// TestHTTPTransport_CutSuccessIsLost: any 2xx reply can carry a billed result,
// so one cut on its way back is lost, up to the end of the range.
func TestHTTPTransport_CutSuccessIsLost(t *testing.T) {
	cases := []cutReplyCase{
		{
			name:    "a 200 cut short of its length",
			handler: lengthFramedCut(http.StatusOK),
		},
		{
			name:    "a 299 cut short of its length",
			handler: lengthFramedCut(lastSuccessStatus),
		},
		{
			name:    "a close-framed 299",
			handler: closeFramedCut(lastSuccessStatus),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dialCut(t, tc).Send(context.Background(), lostTask())

			if _, ok := errors.AsType[*ConnectionLostError](err); !ok {
				t.Errorf("expected a ConnectionLostError, got %v", err)
			}
		})
	}
}

// TestHTTPTransport_CutRefusalKeepsItsError: only a success can carry a billed
// result, so any other reply cut on its way back, such as a 401 or a 429, keeps
// its own error rather than report a lost reply, and that error names its
// status, however the reply was framed.
func TestHTTPTransport_CutRefusalKeepsItsError(t *testing.T) {
	cases := []cutReplyCase{
		{
			name:    "a close-framed 401",
			status:  http.StatusUnauthorized,
			handler: closeFramedCut(http.StatusUnauthorized),
		},
		{
			name:    "a close-framed 429",
			status:  http.StatusTooManyRequests,
			handler: closeFramedCut(http.StatusTooManyRequests),
		},
		{
			name:    "a close-framed 300",
			status:  http.StatusMultipleChoices,
			handler: closeFramedCut(http.StatusMultipleChoices),
		},
		{
			name:    "a 401 cut short of its length",
			status:  http.StatusUnauthorized,
			handler: lengthFramedCut(http.StatusUnauthorized),
		},
		{
			name:    "a 429 cut short of its length",
			status:  http.StatusTooManyRequests,
			handler: lengthFramedCut(http.StatusTooManyRequests),
		},
		{
			name:    "a 429 whose HTTP/2 stream is reset",
			status:  http.StatusTooManyRequests,
			http2:   true,
			handler: resetHTTP2Stream(http.StatusTooManyRequests),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dialCut(t, tc).Send(context.Background(), lostTask())

			if err == nil {
				t.Fatal("expected an error for a cut refusal")
			}
			if _, ok := errors.AsType[*ConnectionLostError](err); ok {
				t.Fatalf("a cut refusal reported a lost reply: %v", err)
			}
			if status := fmt.Sprintf("HTTP %d", tc.status); !strings.Contains(err.Error(), status) {
				t.Errorf("expected the error to name %s, got %v", status, err)
			}
		})
	}
}

// TestHTTPTransport_CutReplyToAUtilityIsNotLost: a task that names no model,
// such as an upload, media storage or a read of a result, holds no billed
// result, so its cut reply is no lost reply. It is still a connection error, so
// a read-back tries its read again.
func TestHTTPTransport_CutReplyToAUtilityIsNotLost(t *testing.T) {
	cases := []cutReplyCase{
		{
			name:    "dropped before the reply",
			handler: droppedBeforeTheReply,
		},
		{
			name:    "cut short of its length",
			handler: lengthFramedCut(http.StatusOK),
		},
		{
			name:    "close-framed and cut",
			handler: closeFramedCut(http.StatusOK),
		},
		{
			name:    "its HTTP/2 stream reset",
			http2:   true,
			handler: resetHTTP2Stream(http.StatusOK),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read := []any{wireTask{
				TaskType: "getTaskDetails",
				TaskUUID: lostTaskUUID,
			}}

			_, err := dialCut(t, tc).Send(context.Background(), read)

			if err == nil {
				t.Fatal("expected an error for a cut reply")
			}
			if _, ok := errors.AsType[*ConnectionLostError](err); ok {
				t.Errorf("the cut reply to a utility reported a lost reply: %v", err)
			}
			if !IsConnectionError(err) {
				t.Errorf("IsConnectionError(%v) = false, want true", err)
			}
		})
	}
}
