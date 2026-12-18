package put

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUploadProgressRecoversTCPRateAfterConnectionClosesBeforeResponse(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != goosLinux && runtime.GOOS != goosDarwin && runtime.GOOS != goosWindows {
		t.Skip("requires socket measurements")
	}
	e := newTestEnv(t)
	first := singleFile(t, e, "first.bin", patterned(999_968, 1))
	second := singleFile(t, e, "second.bin", patterned(999_968, 2))
	opts := e.options(e.cloud.newVolume("weights", ""), first, second)
	opts.Parallelism = 1
	tr := NewHTTPTransport(nil)
	tr.client.Transport.(*http.Transport).TLSClientConfig = e.cloud.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	opts.Transport = tr
	p := captureProgress(&opts)
	start := time.Now()
	opts.now = func() time.Time { return start.Add(time.Duration(e.skew.Load())) }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var aborted atomic.Bool
	e.cloud.fault = func(rq partRequest) *fakeFault {
		if rq.Path != "first.bin" {
			return nil
		}
		if !aborted.Swap(true) {
			panic(http.ErrAbortHandler)
		}
		e.skew.Store(int64(4 * time.Second))
		line, err := p.at(ctx, opts.now())
		label := "(TCP ACK estimate)"
		if runtime.GOOS == goosWindows {
			label = "(TCP estimate)"
		}
		if err != nil || !strings.Contains(line, "0 B of ") || !strings.Contains(line, label+", ETA ") {
			t.Errorf("retry before confirmation = %q, error = %v", line, err)
		}
		return nil
	}
	if summary, err := Run(ctx, opts); err != nil || summary.Added != 2 || summary.BytesSent != 3_000_000 {
		t.Fatalf("summary = %+v, error = %v", summary, err)
	}
}

type blockedProgressWriter struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (w *blockedProgressWriter) Write(b []byte) (int, error) {
	w.once.Do(func() {
		close(w.entered)
		<-w.release
	})
	return len(b), nil
}

func TestBlockedProgressWriterDoesNotBlockPart(t *testing.T) {
	t.Parallel()
	w := &blockedProgressWriter{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	ticks := make(chan time.Time, 1)
	p := newProgress(w, false, time.Second, time.Now, ticks)
	p.begin(uploadPhase, 1, 100)
	defer p.end()
	defer close(w.release)
	ticks <- time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	select {
	case <-w.entered:
	case <-ctx.Done():
		t.Fatal("progress writer was not reached")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a := &partTraffic{progress: p}
		p.startAttempt(a)
		a.gotConn(httptrace.GotConnInfo{})
		a.sent.Store(100)
		p.finishAttempt(a, true)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Error("part waited for stderr")
	}
}
