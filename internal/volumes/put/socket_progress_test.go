package put

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestUploadProgressClosedSocketCountsDeliveredRetryTraffic(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires socket send queue measurements")
	}
	local, target := newWorker(t, func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read request: %v", err)
		}
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	tr := NewHTTPTransport(nil)
	tr.client.Transport.(*http.Transport).TLSClientConfig = local.client.Transport.(*http.Transport).TLSClientConfig.Clone()
	p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
	const size = 1_000_000
	p.begin(uploadPhase, 1, size)
	defer p.end()
	a := &partTraffic{
		file:     &fileState{},
		progress: p,
		now:      time.Now,
	}
	p.startAttempt(a)
	body := &trackedBody{
		Reader:  io.TeeReader(bytes.NewReader(make([]byte, size)), a),
		traffic: a,
	}
	_, err := tr.PutPart(t.Context(), target, body, size)
	p.finishAttempt(a, err == nil)
	if err == nil || a.probe == nil || p.finishedDelivered != size || p.accepted != 0 {
		t.Fatalf("error %v, socket observed %t, delivered %d, accepted %d", err, a.probe != nil, p.finishedDelivered, p.accepted)
	}
}

func TestUploadRateTracksDeliveredBytesDuringBufferDrain(t *testing.T) {
	t.Parallel()
	for _, streams := range []int{1, 32} {
		start := time.Unix(1000, 0)
		p := newProgress(io.Discard, true, time.Second, func() time.Time { return start }, make(chan time.Time))
		p.begin(uploadPhase, streams, 32_000_000)
		var delivered int64
		for range streams {
			a := &partTraffic{
				progress: p,
				probe: &socketProbe{
					delivered: func() (int64, bool) { return delivered / int64(streams), true },
				},
			}
			a.sent.Store(32_000_000 / int64(streams))
			p.startAttempt(a)
		}
		check := func(second int, n int64, want string) {
			t.Helper()
			delivered = n
			if line := p.line(start.Add(time.Duration(second)*time.Second), false); !strings.HasSuffix(line, withSocketLabel(want)) {
				t.Errorf("%d streams, %ds: %s; want %s", streams, second, line, want)
			}
		}
		check(4, 8_000_000, "16.0 Mbit/s, ETA 12s")
		check(8, 16_000_000, "16.0 Mbit/s, ETA 8s")
		check(18, 16_000_000, "sending 0.0 Mbit/s, waiting for TCP progress")
		check(20, 32_000_000, "12.8 Mbit/s, awaiting confirmation")
		p.end()
	}
}

func TestQueueFallbackDoesNotPresentLinkSpeedOrETA(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, true, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 1_000_000)
	defer p.end()
	a := &partTraffic{progress: p}
	p.startAttempt(a)
	a.sent.Store(500_000)
	if line := p.line(start.Add(2*time.Second), false); !strings.HasSuffix(line, "queue rate 2.0 Mbit/s") {
		t.Fatalf("untraced transport: %s", line)
	}
	a.gotConn(httptrace.GotConnInfo{})
	a.sent.Store(1_000_000)
	if line := p.line(start.Add(4*time.Second), false); !strings.HasSuffix(line, "queue rate 2.0 Mbit/s, awaiting confirmation") {
		t.Fatal(line)
	}
}

func TestDelayedACKsDoNotShowStaleETA(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 1_000_000)
	defer p.end()
	var delivered int64 = 250_000
	a := &partTraffic{
		progress: p,
		probe:    &socketProbe{delivered: func() (int64, bool) { return delivered, true }},
	}
	p.startAttempt(a)
	a.sent.Store(1_000_000)
	if line := p.line(start.Add(time.Second), false); strings.Contains(line, "Mbit/s") {
		t.Fatalf("cold socket rate: %s", line)
	}
	if line := p.line(start.Add(4*time.Second), false); !strings.HasSuffix(line, "ETA 12s") {
		t.Fatal(line)
	}
	if line := p.line(start.Add(5*time.Second), false); strings.Contains(line, "ETA") || !strings.HasSuffix(line, "waiting for TCP progress") {
		t.Fatal(line)
	}
	delivered = 1_000_000
	if line := p.line(start.Add(6*time.Second), false); !strings.HasSuffix(line, "awaiting confirmation") {
		t.Fatal(line)
	}
}

func TestLostSocketMeasurementSwitchesToQueueRate(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 1_000_000)
	defer p.end()
	valid := true
	a := &partTraffic{
		progress: p,
		probe:    &socketProbe{delivered: func() (int64, bool) { return 250_000, valid }},
	}
	p.startAttempt(a)
	a.sent.Store(500_000)
	if line := p.line(start.Add(2*time.Second), false); !strings.HasSuffix(line, withSocketLabel("sending 1.0 Mbit/s, ETA 6s")) {
		t.Fatal(line)
	}
	valid = false
	if line := p.line(start.Add(4*time.Second), false); !strings.HasSuffix(line, "queue rate 1.0 Mbit/s") {
		t.Fatal(line)
	}
	p.finishAttempt(a, false)
	if p.finishedDelivered != 250_000 || p.finishedQueued != 500_000 || p.accepted != 0 {
		t.Fatalf("finished: %d delivered, %d queued, %d accepted", p.finishedDelivered, p.finishedQueued, p.accepted)
	}
	retry := measuredAttempt(p)
	retry.sent.Add(250_000)
	if line := p.line(start.Add(5*time.Second), false); !strings.HasSuffix(line, withSocketLabel("sending 0.8 Mbit/s, ETA 8s")) {
		t.Fatalf("retry included unobserved or unconfirmed bytes: %s", line)
	}
	if line := p.line(start.Add(6*time.Second), false); strings.Contains(line, "waiting for TCP progress") {
		t.Fatalf("no bytes are still in flight: %s", line)
	}
}

func TestFinishedSocketTraceCannotChangeNextWave(t *testing.T) {
	t.Parallel()
	p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
	p.begin(uploadPhase, 1, 100)
	a := &partTraffic{progress: p}
	p.startAttempt(a)
	p.finishAttempt(a, true)
	p.begin(uploadPhase, 1, 100)
	defer p.end()
	a.gotConn(httptrace.GotConnInfo{})
	a.probe = &socketProbe{delivered: func() (int64, bool) { return 0, false }}
	a.sampleBeforeClose()
	if p.seenSocket || len(p.attempts) != 0 || a.probe.responseSeen {
		t.Fatal("a completed request changed the next wave's rate source")
	}
}

func TestUploadTimeEstimatesAtOneByteBoundaries(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 2)
	defer p.end()
	a := measuredAttempt(p)
	a.sent.Add(1)
	if line := p.line(start.Add(2*time.Second), false); !strings.HasSuffix(line, withSocketLabel("sending <0.1 Mbit/s, ETA 2s")) {
		t.Fatal(line)
	}
	p.bytesTot = 1_000_001
	a.sent.Add(999_999)
	if line := p.line(start.Add(3*time.Second), false); !strings.HasSuffix(line, withSocketLabel("sending 2.7 Mbit/s, ETA 1s")) {
		t.Fatal(line)
	}
	a.sent.Add(1)
	if line := p.line(start.Add(4*time.Second), false); strings.Contains(line, "ETA") {
		t.Fatal(line)
	}
}

func TestSendWindowRecordsJitteredTicks(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	for _, jitter := range []time.Duration{0, 4 * time.Millisecond} {
		w := sendWindow{
			start:   start,
			samples: []sendSample{{at: start}},
		}
		w.rate(start.Add(time.Second+jitter), 8_000_000)
		second := 2*time.Second + time.Millisecond
		got := formatSendRate(w.rate(start.Add(second), 9_000_000))
		if got != "36.0 Mbit/s" || len(w.samples) != 3 {
			t.Errorf("jitter %v: rate %s, samples %d", jitter, got, len(w.samples))
		}
	}
}
