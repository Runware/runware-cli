package put

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"testing"
	"time"
)

type responseTraceTransport func(*http.Request) (*http.Response, error)

func (t responseTraceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func (a *partTraffic) sampleBeforeClose() { a.finishResponse(nil, true) }

func TestUploadTraceThroughEarlyHints(t *testing.T) {
	t.Parallel()
	requireUploadTraceCounters(t)
	for _, disconnect := range []bool{false, true} {
		name := "connection reuse"
		if disconnect {
			name = "disconnected"
		}
		t.Run(name, func(t *testing.T) {
			const size = 1 << 20
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			continued, hint := make(chan struct{}), make(chan struct{})
			received, sendFinal := make(chan struct{}), make(chan struct{})
			final, returnFinal := make(chan struct{}), make(chan struct{})
			peers := make(chan string, 2)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				peers <- r.RemoteAddr
				if r.Proto != "HTTP/1.1" {
					t.Errorf("unexpected protocol %s", r.Proto)
				}
				if r.URL.Path == "/next" {
					_, _ = io.Copy(io.Discard, r.Body)
					_, _ = io.WriteString(w, `{"partNumber":1,"ack":"ok"}`)
					return
				}
				if disconnect {
					w.WriteHeader(http.StatusContinue)
				}
				w.WriteHeader(http.StatusEarlyHints)
				if n, err := io.Copy(io.Discard, r.Body); err != nil || n != size {
					t.Errorf("received %d bytes, error %v", n, err)
					return
				}
				close(received)
				select {
				case <-sendFinal:
				case <-ctx.Done():
					return
				}
				if disconnect {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Length", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)
			tr := NewHTTPTransport(nil)
			base := tr.client.Transport.(*http.Transport)
			base.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			base.MaxConnsPerHost = 1
			t.Cleanup(base.CloseIdleConnections)
			tr.client.Transport = responseTraceTransport(func(req *http.Request) (*http.Response, error) {
				resp, err := base.RoundTrip(req)
				if req.URL.Path == "/first" && err == nil {
					close(final)
					select {
					case <-returnFinal:
					case <-ctx.Done():
					}
				}
				return resp, err
			})
			p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
			p.begin(uploadPhase, 1, size)
			defer p.end()
			a := &partTraffic{
				file:     &fileState{},
				progress: p,
				now:      time.Now,
			}
			p.startAttempt(a)
			traced := httptrace.WithClientTrace(a.trace(ctx), &httptrace.ClientTrace{
				Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
					switch code {
					case http.StatusContinue:
						close(continued)
					case http.StatusEarlyHints:
						close(hint)
					}
					return nil
				},
			})
			// Read ahead farther than this request sends; another request must not get it credited.
			prefetch := bufio.NewReaderSize(io.TeeReader(bytes.NewReader(make([]byte, 4*size)), a), 4*size)
			body, writer := io.Pipe()
			defer func() { _ = body.Close() }()
			go func() {
				const prefix = 64 << 10
				_, err := io.CopyN(writer, prefetch, prefix)
				if err == nil {
					select {
					case <-hint:
						_, err = io.CopyN(writer, prefetch, size-prefix)
					case <-ctx.Done():
						err = context.Cause(ctx)
					}
				}
				_ = writer.CloseWithError(err)
			}()
			done := make(chan error, 1)
			target := Target{
				URL:        srv.URL + "/first",
				PartNumber: 1,
			}
			go func() {
				_, err := tr.PutPart(traced, target, body, size)
				done <- err
			}()
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-ctx.Done():
					t.Fatal(context.Cause(ctx))
				}
			}
			check := func(wantMeasured bool) {
				t.Helper()
				p.mu.Lock()
				defer p.mu.Unlock()
				n, ok := a.observed(a.sent.Load())
				if n < size/2 || n > size+(64<<10) || ok != wantMeasured {
					t.Errorf("estimate = %d, %t for %d socket bytes and %d body bytes read", n, ok, size, a.sent.Load())
				}
			}
			wait(received)
			if disconnect {
				wait(continued)
			}
			check(true)
			close(sendFinal)
			if !disconnect {
				wait(final)
				next := Target{
					URL:        srv.URL + "/next",
					PartNumber: 1,
				}
				if _, err := tr.PutPart(ctx, next, bytes.NewReader(make([]byte, 2*size)), 2*size); err != nil {
					t.Fatal(err)
				}
				if first, next := <-peers, <-peers; first != next {
					t.Fatalf("second request used another connection: %s, %s", first, next)
				}
				check(true)
				close(returnFinal)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("expected the first request to fail")
				}
			case <-ctx.Done():
				t.Fatal(context.Cause(ctx))
			}
			check(!disconnect)
		})
	}
}
