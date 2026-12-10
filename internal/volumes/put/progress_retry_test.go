package put

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type progressPartFunc func(context.Context, Target, io.Reader, int64) (Secret, error)

func (f progressPartFunc) PutPart(ctx context.Context, target Target, body io.Reader, size int64) (Secret, error) {
	return f(ctx, target, body, size)
}

func withSocketLabel(line string) string {
	return strings.Replace(line, "Mbit/s", "Mbit/s "+socketRateLabel, 1)
}

func observeReads(a *partTraffic) {
	a.progress.mu.Lock()
	defer a.progress.mu.Unlock()
	a.probe = &socketProbe{delivered: func() (int64, bool) { return a.sent.Load(), true }}
}

func measuredAttempt(p *progress) *partTraffic {
	a := &partTraffic{progress: p}
	p.startAttempt(a)
	observeReads(a)
	return a
}

func withDeliveredReads(tr Transport) Transport {
	return progressPartFunc(func(ctx context.Context, target Target, body io.Reader, size int64) (Secret, error) {
		httptrace.ContextClientTrace(ctx).GotConn = nil // Keep the synthetic probe on the fixture's HTTP connection.
		observeReads(ctx.Value(tracedPartKey{}).(*partTraffic))
		return tr.PutPart(ctx, target, body, size)
	})
}

type sampledProgress struct {
	lockedBuffer
	ticks chan time.Time
	armed atomic.Bool
	line  chan string
}

func captureProgress(opts *Options) *sampledProgress {
	w := &sampledProgress{
		ticks: make(chan time.Time),
		line:  make(chan string, 1),
	}
	opts.tick = w.ticks
	opts.progressEvery = time.Second
	opts.Progress = w
	return w
}

func (w *sampledProgress) Write(p []byte) (int, error) {
	n, err := w.lockedBuffer.Write(p)
	if w.armed.Swap(false) {
		w.line <- string(p)
	}
	return n, err
}

func (w *sampledProgress) at(ctx context.Context, now time.Time) (string, error) {
	w.armed.Store(true)
	select {
	case w.ticks <- now:
	case <-ctx.Done():
		return "", context.Cause(ctx)
	}
	select {
	case line := <-w.line:
		return line, nil
	case <-ctx.Done():
		return "", context.Cause(ctx)
	}
}

func TestFailedUploadReportsOnlyConfirmedBytes(t *testing.T) {
	t.Parallel()
	for name, failAt := range map[string]int{
		"before first acknowledgement": 1,
		"after first acknowledgement":  2,
	} {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t)
			first := singleFile(t, e, "a.bin", patterned(999_968, 1))
			second := singleFile(t, e, "b.bin", patterned(999_968, 2))
			opts := e.options(e.cloud.newVolume("weights", ""), first, second)
			opts.Parallelism = 1
			progress := captureProgress(&opts)
			start := time.Now()
			opts.now = func() time.Time { return start.Add(time.Duration(e.skew.Load())) }
			refusal := &ProblemError{
				Status: http.StatusBadRequest,
				Slug:   slugPartLengthMismatch,
			}
			transport := opts.Transport
			calls := 0
			var running string
			opts.Transport = withDeliveredReads(progressPartFunc(func(ctx context.Context, target Target, body io.Reader, size int64) (Secret, error) {
				calls++
				if calls != failAt {
					return transport.PutPart(ctx, target, body, size)
				}
				for second := 1; second <= 2; second++ {
					if _, err := io.CopyN(io.Discard, body, 100_000); err != nil {
						return "", err
					}
					e.skew.Store(int64(time.Duration(second) * time.Second))
					var err error
					running, err = progress.at(ctx, opts.now())
					if err != nil {
						return "", err
					}
				}
				if _, err := io.CopyN(io.Discard, body, 50_000); err != nil {
					return "", err
				}
				e.skew.Store(int64(5 * time.Second))
				return "", refusal
			}))

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, err := Run(ctx, opts)
			if !errors.Is(err, refusal) || e.cloud.count("complete-file") != failAt-1 {
				t.Fatalf("completed %d, error %v; want %d and the original refusal", e.cloud.count("complete-file"), err, failAt-1)
			}
			out := progress.String()
			_, final, _ := strings.Cut(out, running)
			if !strings.Contains(running, "ETA ") || !strings.Contains(final, "uploading:") ||
				strings.Contains(final, "ETA ") || strings.Contains(final, "sending ") || strings.Contains(out, "no new bytes to upload") {
				t.Fatalf("want ETA only while the upload is running:\n%s", out)
			}
			if failAt == 2 && (strings.Count(out, "transfer:") != 1 ||
				!strings.HasSuffix(out, "transfer: 976.6 KiB confirmed in 5s, average 1.6 Mbit/s\n")) {
				t.Errorf("want one average for the acknowledged 1,000,000 bytes:\n%s", out)
			}
		})
	}
}

func TestRetryETAWhilePartIsUnacknowledged(t *testing.T) {
	t.Parallel()
	type retryCase struct {
		name           string
		failedBytes    int64
		secondWave     bool
		wantRateAndETA string
	}
	for _, tc := range []retryCase{
		{
			name:           "partly read attempt",
			failedBytes:    500_000,
			wantRateAndETA: "1.5 Mbit/s, ETA 4s",
		},
		{
			name:           "fully read attempt",
			failedBytes:    1_000_000,
			wantRateAndETA: "2.5 Mbit/s, ETA 2s",
		},
		{
			name:           "new wave after a successful retry",
			failedBytes:    500_000,
			secondWave:     true,
			wantRateAndETA: "0.5 Mbit/s, ETA 12s",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			content := patterned(999_968, 1)
			paths := []string{singleFile(t, e, "first.bin", content)}
			if tc.secondWave {
				paths = append(paths, singleFile(t, e, "second.bin", content))
				e.cloud.onDeclare = func(batch FileDeclarations) {
					if d := batch.Files[0]; d.Path == "second.bin" {
						e.cloud.mu.Lock()
						delete(e.cloud.blobs, blobKey{
							sha:  d.SHA256,
							size: d.Size,
						})
						e.cloud.mu.Unlock()
						e.skew.Add(int64(5 * time.Second))
					}
				}
			}
			opts := e.options(e.cloud.newVolume("weights", ""), paths...)
			opts.Parallelism = 1
			start := time.Now()
			opts.now = func() time.Time { return start.Add(time.Duration(e.skew.Load())) }
			progress := captureProgress(&opts)
			transport := opts.Transport
			calls := 0
			var sampled string
			opts.Transport = withDeliveredReads(progressPartFunc(func(ctx context.Context, target Target, body io.Reader, size int64) (Secret, error) {
				calls++
				if calls == 1 {
					if _, err := io.CopyN(io.Discard, body, tc.failedBytes); err != nil {
						return "", err
					}
					return "", io.ErrUnexpectedEOF
				}
				if calls == len(paths)+1 {
					var prefix bytes.Buffer
					if _, err := io.CopyN(&prefix, body, 250_000); err != nil {
						return "", err
					}
					e.skew.Add(int64(4 * time.Second))
					var err error
					sampled, err = progress.at(ctx, opts.now())
					if err != nil {
						return "", err
					}
					body = io.MultiReader(&prefix, body)
				}
				return transport.PutPart(ctx, target, body, size)
			}))

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			sum, err := Run(ctx, opts)
			wantSent := int64(len(paths))*1_000_000 + tc.failedBytes
			if err != nil || sum.BytesSent != wantSent || sum.Reused != 0 {
				t.Fatalf("sent %d, reused %d, error %v; want %d sent and both attempts accounted for", sum.BytesSent, sum.Reused, err, wantSent)
			}
			if !strings.Contains(sampled, "0/1 files, 0 B of 976.6 KiB confirmed (0%)") ||
				!strings.HasSuffix(sampled, withSocketLabel(tc.wantRateAndETA)+"\n") {
				t.Errorf("progress after 250,000 fresh bytes = %q, want unacknowledged with %s", sampled, tc.wantRateAndETA)
			}
		})
	}
}
