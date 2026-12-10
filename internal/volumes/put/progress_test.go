package put

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestTransferDurationRounding(t *testing.T) {
	t.Parallel()
	for elapsed, display := range map[time.Duration]string{
		781 * time.Nanosecond:    "781ns",
		12346 * time.Microsecond: "12ms",
		4560 * time.Millisecond:  "4.6s",
		61560 * time.Millisecond: "1m2s",
	} {
		var out bytes.Buffer
		start := time.Unix(1000, 0)
		p := &progress{
			w:           &out,
			confirmed:   1000,
			firstUpload: start,
			lastUpload:  start.Add(elapsed),
		}
		p.reportTransfer(true)
		if !strings.Contains(out.String(), " confirmed in "+display+", average ") {
			t.Errorf("elapsed %v: %s", elapsed, out.String())
		}
	}
}

func TestFormatBytes(t *testing.T) {
	t.Parallel()
	for n, want := range map[int64]string{
		0:               "0 B",
		1023:            "1023 B",
		1024:            "1.0 KiB",
		1536:            "1.5 KiB",
		5 << 20:         "5.0 MiB",
		250 << 30:       "250.0 GiB",
		3 << 40:         "3.0 TiB",
		1<<20 - 1:       "1024.0 KiB",
		10270159184:     "9.6 GiB",
		1<<62 + 1<<61:   "6.0 EiB",
		(1 << 50) * 2.5: "2.5 PiB",
	} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestHashProgressLine(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := &progress{
		phase:    hashPhase,
		started:  start,
		filesTot: 10,
		bytesTot: 100 << 20,
	}
	p.files.Store(3)
	p.bytes.Store(25 << 20)

	if got, want := p.line(start.Add(5*time.Second), false), "hashing: 3/10 files, 25.0 MiB of 100.0 MiB (25%), 5.0 MiB/s, ETA 15s"; got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
	if got := p.line(start.Add(500*time.Millisecond), false); strings.Contains(got, "/s") || strings.Contains(got, "ETA") {
		t.Errorf("line %q reports a rate before a second has passed", got)
	}
	p.bytes.Store(100 << 20)
	if got := p.line(start.Add(20*time.Second), false); strings.Contains(got, "ETA") || !strings.Contains(got, "(100%)") {
		t.Errorf("line %q for a finished phase", got)
	}
}

func TestUploadProgressUsesRecentSends(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Minute, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 2, 100_000_000)
	t.Cleanup(p.end)
	a := measuredAttempt(p)
	line := func(second int, want string) {
		t.Helper()
		if got := p.line(start.Add(time.Duration(second)*time.Second), false); got != withSocketLabel(want) {
			t.Errorf("at %ds: got %q, want %q", second, got, want)
		}
	}

	a.sent.Add(15_000_000)
	line(3, "uploading: 0/2 files, 0 B of 95.4 MiB confirmed (0%), sending 40.0 Mbit/s, ETA 17s")
	p.addBytes(10_000_000)
	a.sent.Add(5_000_000)
	line(5, "uploading: 0/2 files, 9.5 MiB of 95.4 MiB confirmed (10%), sending 32.0 Mbit/s, ETA 20s")
	a.sent.Add(10_000_000)
	line(15, "uploading: 0/2 files, 9.5 MiB of 95.4 MiB confirmed (10%), sending 8.0 Mbit/s, ETA 1m10s")
	line(16, "uploading: 0/2 files, 9.5 MiB of 95.4 MiB confirmed (10%), sending 7.2 Mbit/s")
	line(25, "uploading: 0/2 files, 9.5 MiB of 95.4 MiB confirmed (10%), sending 0.0 Mbit/s")
	a.sent.Add(70_000_000)
	line(26, "uploading: 0/2 files, 9.5 MiB of 95.4 MiB confirmed (10%), sending 56.0 Mbit/s, awaiting confirmation")
	p.addBytes(90_000_000)
	p.fileDone()
	p.fileDone()
	line(27, "uploading: 2/2 files, 95.4 MiB of 95.4 MiB confirmed (100%), sending 56.0 Mbit/s")
}

func TestUploadProgressSmallAndCoalescedSamples(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Minute, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 1<<40)
	t.Cleanup(p.end)
	a := measuredAttempt(p)
	a.sent.Add(1)
	line := p.line(start.Add(2*time.Second), false)
	if !strings.HasSuffix(line, withSocketLabel("sending <0.1 Mbit/s")) {
		t.Errorf("a one-byte sample should not give an unrepresentable ETA: %s", line)
	}
	if got := p.line(start.Add(2*time.Second), false); got != line {
		t.Errorf("a repeated tick changed the rate: %s", got)
	}
	for i := 1; i <= 1500; i++ {
		a.sent.Add(1250)
		line = p.line(start.Add(2*time.Second+time.Duration(i)*10*time.Millisecond), false)
	}
	if n := len(p.window.samples); n > 12 || !strings.Contains(line, withSocketLabel("sending 1.0 Mbit/s, ETA")) {
		t.Errorf("coalesced samples: %d retained, %s", n, line)
	}
}

func TestUploadProgressParallelRetryAndLateAck(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	first := singleFile(t, e, "first.bin", patterned(1_999_952, 1))
	second := singleFile(t, e, "second.bin", patterned(1_999_952, 2))
	opts := e.options(e.cloud.newVolume("weights", ""), first, second)
	start := time.Now()
	var elapsed atomic.Int64
	opts.now = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	ticks := make(chan time.Time)
	opts.tick = ticks

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	gates := make(chan chan struct{})
	hold := func() {
		release := make(chan struct{})
		select {
		case gates <- release:
			select {
			case <-release:
			case <-ctx.Done():
			}
		case <-ctx.Done():
		}
	}
	opts.Transport = withDeliveredReads(&partHook{
		Transport: opts.Transport,
		after:     1_000_000,
		hook:      func(int) { hold() },
	})
	e.cloud.fault = func(rq partRequest) *fakeFault {
		if rq.Path == "first.bin" {
			if rq.Attempt == 1 {
				return &fakeFault{Status: http.StatusServiceUnavailable}
			}
			hold()
		}
		return nil
	}

	var sum Summary
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		sum, err = Run(ctx, opts)
	}()
	defer func() {
		cancel()
		<-done
	}()
	next := func() chan struct{} {
		t.Helper()
		select {
		case gate := <-gates:
			return gate
		case <-done:
			t.Fatalf("transfer ended early: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return nil
	}
	check := func(at time.Duration, want string) {
		t.Helper()
		elapsed.Store(int64(at))
		select {
		case ticks <- start.Add(at):
		case <-done:
			t.Fatalf("transfer ended before progress tick: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		waitFor(t, want, func() bool { return strings.Contains(e.progress.String(), withSocketLabel(want)+"\n") })
	}
	a, b := next(), next()
	check(2*time.Second, "0 B of 3.8 MiB confirmed (0%), sending 8.0 Mbit/s, ETA 2s")
	close(a)
	close(b)
	retry := next()
	waitFor(t, "the other part's acknowledgement", func() bool { return e.cloud.count("complete-file") == 1 })
	check(4*time.Second, "1.9 MiB of 3.8 MiB confirmed (50%), sending 10.0 Mbit/s, ETA 1s")
	close(retry)
	ack := next()
	check(5*time.Second, "1.9 MiB of 3.8 MiB confirmed (50%), sending 9.6 Mbit/s, awaiting confirmation")
	elapsed.Store(int64(6 * time.Second))
	close(ack)
	<-done
	if err != nil || sum.BytesSent != 6_000_000 || !strings.HasSuffix(e.progress.String(), "transfer: 3.8 MiB confirmed in 6s, average 5.3 Mbit/s\n") {
		t.Fatalf("sent %d, err %v, progress:\n%s", sum.BytesSent, err, e.progress.String())
	}
}

func TestProgressHiddenSamplesDoNotConsumeVisibleMovement(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var buf lockedBuffer
		p := newProgress(&buf, false, 5*time.Second, time.Now, nil)
		p.begin(uploadPhase, 1, 100_000_000)
		defer p.end()
		a := measuredAttempt(p)
		synctest.Wait()
		for second := 1; second <= 20; second++ {
			if second == 4 || second == 9 {
				a.sent.Add(5_000_000)
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) != 4 || !strings.HasSuffix(lines[0], withSocketLabel("sending 8.0 Mbit/s, ETA 1m35s")) ||
			!strings.HasSuffix(lines[1], withSocketLabel("sending 8.0 Mbit/s, ETA 1m30s")) || strings.Contains(lines[2], "ETA") ||
			!strings.HasSuffix(lines[3], withSocketLabel("sending 0.0 Mbit/s")) {
			t.Errorf("expected two moving intervals, then two idle intervals: %s", buf.String())
		}
	})
}

func TestNilProgressIsSilent(t *testing.T) {
	t.Parallel()
	var p *progress
	p.begin(hashPhase, 1, 1)
	p.addBytes(1)
	p.fileDone()
	p.end()
	if got := newProgress(nil, true, time.Second, time.Now, nil); got != nil {
		t.Error("a progress without a writer is not nil")
	}
}

// TestProgressIntervals: a line every few seconds off a terminal, and a rewrite each second on one.
func TestProgressIntervals(t *testing.T) {
	t.Parallel()
	if p := newProgress(io.Discard, false, 0, time.Now, nil); p.every < time.Second || p.every > 10*time.Second {
		t.Errorf("the default interval off a terminal is %v, want a few seconds", p.every)
	}
	if p := newProgress(io.Discard, true, 0, time.Now, nil); p.every != time.Second {
		t.Errorf("the default interval on a terminal is %v, want one second", p.every)
	}
	if p := newProgress(io.Discard, true, 7*time.Second, time.Now, nil); p.every != time.Second {
		t.Errorf("a terminal given 7s rewrites every %v, want one second", p.every)
	}
	if p := newProgress(io.Discard, false, 7*time.Second, time.Now, nil); p.every != 7*time.Second {
		t.Errorf("a writer given 7s prints every %v, want 7s", p.every)
	}
}

// waitFor polls until cond holds, for the one goroutine that prints on a tick.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 400 {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestProgressTerminalRewritesOneLine(t *testing.T) {
	t.Parallel()
	var buf lockedBuffer
	tick := make(chan time.Time)
	now := time.Unix(1000, 0)
	p := newProgress(&buf, true, time.Minute, func() time.Time { return now }, tick)

	p.begin(hashPhase, 2, 2048)
	p.addBytes(1024)
	p.fileDone()
	tick <- now
	waitFor(t, "the first line", func() bool { return strings.Contains(buf.String(), "hashing: 1/2 files, 1.0 KiB of 2.0 KiB (50%)") })
	p.addBytes(1024)
	p.fileDone()
	p.end()

	out := buf.String()
	if strings.Count(out, "\r") != 2 || strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Errorf("terminal output = %q, want two carriage-return lines and one final newline", out)
	}
	if !strings.Contains(out, "hashing: 2/2 files, 2.0 KiB of 2.0 KiB (100%)") {
		t.Errorf("terminal output lacks the last state: %q", out)
	}
}

func TestProgressPrintsLinesWithoutATerminal(t *testing.T) {
	t.Parallel()
	var buf lockedBuffer
	tick := make(chan time.Time)
	now := time.Unix(1000, 0)
	p := newProgress(&buf, false, time.Minute, func() time.Time { return now }, tick)

	p.begin(uploadPhase, 1, 2048)
	p.addBytes(1024)
	tick <- now
	waitFor(t, "the periodic line", func() bool {
		return strings.Contains(buf.String(), "uploading: 0/1 files, 1.0 KiB of 2.0 KiB confirmed (50%)\n")
	})
	p.addBytes(1024)
	p.fileDone()
	p.end()

	out := buf.String()
	if strings.Contains(out, "\r") || strings.Count(out, "\n") != 2 {
		t.Errorf("output = %q, want two plain lines", out)
	}
	if !strings.HasSuffix(out, "uploading: 1/1 files, 2.0 KiB of 2.0 KiB confirmed (100%)\n") {
		t.Errorf("output lacks the last state: %q", out)
	}
}

func TestProgressPhasesEndEachOther(t *testing.T) {
	t.Parallel()
	var buf lockedBuffer
	p := newProgress(&buf, false, time.Minute, time.Now, nil)

	p.begin(hashPhase, 1, 10)
	p.addBytes(10)
	p.fileDone()
	p.begin(uploadPhase, 1, 20)
	p.end()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "hashing: 1/1 files") || !strings.HasPrefix(lines[1], "uploading: 0/1 files") {
		t.Errorf("lines = %q, want a last line for each phase", lines)
	}
}
