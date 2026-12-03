package transport

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

// lostTask is a sync task whose reply the tests below lose.
func lostTask() []any {
	return []any{map[string]string{
		"taskType": "imageInference",
		"taskUUID": lostTaskUUID,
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
	if lost.TaskUUID != lostTaskUUID || lost.TaskType != "imageInference" {
		t.Errorf("ConnectionLostError names %s %s, want imageInference %s", lost.TaskType, lost.TaskUUID, lostTaskUUID)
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
	tasks := []any{map[string]string{
		"taskType":       "imageInference",
		"taskUUID":       lostTaskUUID,
		"positivePrompt": strings.Repeat("a", 32<<20),
	}}

	_, err = tr.Send(context.Background(), tasks)

	if err == nil {
		t.Fatal("expected an error from a connection closed during the write")
	}
	if _, ok := errors.AsType[*ConnectionLostError](err); ok {
		t.Errorf("a request cut while being sent reported a lost reply: %v", err)
	}
}
