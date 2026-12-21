package put

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func requireUploadTraceCounters(t *testing.T) {
	t.Helper()
	if runtime.GOOS != goosLinux && runtime.GOOS != goosDarwin && runtime.GOOS != goosWindows {
		t.Skip("requires socket measurements")
	}
}

func TestUploadTraceUsesOnlyAccountedDirectHTTP1Connections(t *testing.T) {
	t.Parallel()
	requireUploadTraceCounters(t)
	const proxyCase = "proxy"
	for _, name := range []string{"direct", "wrapped", proxyCase, "uncounted", "http2"} {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t)
			tr := NewHTTPTransport(nil)
			base := tr.client.Transport.(*http.Transport)
			t.Cleanup(base.CloseIdleConnections)
			switch name {
			case proxyCase:
				proxy, connects := uploadTestProxy(t, e.cloud.server.Listener.Addr().String())
				base.Proxy = traceUploadProxy(http.ProxyURL(proxy))
				t.Cleanup(func() {
					if connects.Load() == 0 {
						t.Error("upload did not reach the configured proxy")
					}
				})
			case "uncounted":
				base.DialContext = (&net.Dialer{}).DialContext
			case "http2":
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.ProtoMajor != 2 {
						t.Errorf("protocol = %s, want HTTP/2", r.Proto)
					}
					e.cloud.servePart(w, r)
				}))
				srv.EnableHTTP2 = true
				srv.StartTLS()
				t.Cleanup(srv.Close)
				e.cloud.server = srv
				base.ForceAttemptHTTP2 = true
			}
			base.TLSClientConfig = e.cloud.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			first := singleFile(t, e, "first.bin", patterned(999_968, 1))
			second := singleFile(t, e, "second.bin", patterned(999_968, 2))
			opts := e.options(e.cloud.newVolume("weights", ""), first, second)
			opts.Transport = tr
			if name == "wrapped" {
				wrapped := NewHTTPTransport(tr.client)
				opts.Transport = progressPartFunc(func(ctx context.Context, target Target, body io.Reader, size int64) (Secret, error) {
					return wrapped.PutPart(ctx, target, io.LimitReader(body, size), size)
				})
			}
			opts.Parallelism = 1
			p := captureProgress(&opts)
			start := time.Now()
			opts.now = func() time.Time { return start.Add(time.Duration(e.skew.Load())) }
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var sampled atomic.Bool
			e.cloud.fault = func(partRequest) *fakeFault {
				if sampled.Swap(true) {
					return nil
				}
				e.skew.Store(int64(4 * time.Second))
				line, err := p.at(ctx, opts.now())
				wantSocket := name == "direct" || name == "wrapped"
				if err != nil || !strings.Contains(line, "0 B of ") ||
					strings.Contains(line, socketRateLabel) != wantSocket ||
					strings.Contains(line, "ETA ") != wantSocket ||
					strings.Contains(line, "queue rate ") == wantSocket ||
					(name == proxyCase && strings.Contains(line, "interface ")) {
					t.Errorf("before acknowledgement: %q, error = %v", line, err)
				}
				return nil
			}
			if summary, err := Run(ctx, opts); err != nil || summary.Added != 2 || !sampled.Load() {
				t.Fatalf("summary = %+v, error = %v, sampled = %t", summary, err, sampled.Load())
			}
		})
	}
}

func uploadTestProxy(t *testing.T, origin string) (*url.URL, *atomic.Int32) {
	t.Helper()
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != origin {
			http.Error(w, "unexpected tunnel", http.StatusBadRequest)
			return
		}
		upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", origin)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = upstream.Close() }()
		client, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = client.Close() }()
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		connects.Add(1)
		go func() {
			_, _ = io.Copy(upstream, buf)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(client, upstream)
	}))
	t.Cleanup(proxy.Close)
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u, &connects
}

func TestUploadTraceStopsCountingWhenTheConnectionCanBeReused(t *testing.T) {
	t.Parallel()
	for _, finalOK := range []bool{true, false} {
		p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
		p.begin(uploadPhase, 1, 100)
		delivered, readable := int64(20), true
		a := &partTraffic{
			progress: p,
			probe:    &socketProbe{delivered: func() (int64, bool) { return delivered, readable }},
		}
		p.startAttempt(a)
		a.sent.Store(100)
		if n, ok := a.observed(100); !ok || n != 20 {
			t.Fatalf("initial estimate = %d, %t", n, ok)
		}
		delivered, readable = 40, finalOK
		a.sampleBeforeClose()
		delivered, readable = 90, true
		want := int64(20)
		if finalOK {
			want = 40
		}
		if n, ok := a.observed(100); n != want || ok != finalOK {
			t.Errorf("after connection reuse = %d, %t; want %d, %t", n, ok, want, finalOK)
		}
		p.end()
	}
}

func TestUploadTraceProxySelectionSuspendsDirectETABeforeBody(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 2, 4_000_000)
	defer p.end()
	direct := measuredAttempt(p)
	pending := &partTraffic{progress: p}
	p.startAttempt(pending)
	check := func(second int, wantSocket bool) {
		t.Helper()
		direct.sent.Add(250_000)
		line := p.line(start.Add(time.Duration(second)*time.Second), false)
		if strings.Contains(line, socketRateLabel) != wantSocket || strings.Contains(line, "ETA ") != wantSocket ||
			strings.Contains(line, "queue rate ") == wantSocket {
			t.Errorf("at %ds: %s", second, line)
		}
	}
	check(2, true)
	req, err := http.NewRequestWithContext(pending.trace(t.Context()), http.MethodPut, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := traceUploadProxy(func(*http.Request) (*url.URL, error) { return nil, io.ErrUnexpectedEOF })(req); err == nil {
		t.Fatal("expected proxy selection to fail")
	}
	check(3, true)
	proxy := &url.URL{
		Scheme: "http",
		Host:   "proxy.example",
	}
	if _, err := traceUploadProxy(http.ProxyURL(proxy))(req); err != nil {
		t.Fatal(err)
	}
	check(4, false)
	p.finishAttempt(pending, false)
	check(5, true)
}
