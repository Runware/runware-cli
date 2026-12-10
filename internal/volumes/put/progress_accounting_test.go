package put

import (
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestUploadProgressAccountsForCompletedAttempt(t *testing.T) {
	t.Parallel()
	const size = 1_000_000
	type finishCase struct {
		name      string
		probed    bool
		success   bool
		delivered int64
		accepted  int64
		want      string
	}
	for _, tc := range []finishCase{
		{
			name:      "success with a partial socket sample",
			probed:    true,
			success:   true,
			delivered: size,
			accepted:  size,
			want:      withSocketLabel("sending 2.0 Mbit/s, ETA 4s"),
		},
		{
			name:      "failure with a partial socket sample",
			probed:    true,
			delivered: 250_000,
			want:      withSocketLabel("sending 0.5 Mbit/s"),
		},
		{
			name:     "success without a socket sample",
			success:  true,
			accepted: size,
			want:     "queue rate 2.0 Mbit/s",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Unix(1000, 0)
			p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
			p.begin(uploadPhase, 1, 2*size)
			defer p.end()
			a := &partTraffic{progress: p}
			if tc.probed {
				a.probe = &socketProbe{delivered: func() (int64, bool) { return 250_000, true }}
			}
			p.startAttempt(a)
			a.sent.Store(size)
			p.line(start.Add(2*time.Second), false)
			p.finishAttempt(a, tc.success)
			if p.finishedDelivered != tc.delivered || p.accepted != tc.accepted {
				t.Errorf("finished delivery = %d, accepted = %d; want %d, %d", p.finishedDelivered, p.accepted, tc.delivered, tc.accepted)
			}
			if line := p.line(start.Add(4*time.Second), false); !strings.HasSuffix(line, tc.want) {
				t.Errorf("after finish: %s; want suffix %s", line, tc.want)
			}
		})
	}
}

func TestUploadProgressKeepsLastResponseSampleWhenSocketCloses(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 1_000_000)
	defer p.end()
	open := true
	a := &partTraffic{
		progress: p,
		probe:    &socketProbe{delivered: func() (int64, bool) { return 250_000, open }},
	}
	p.startAttempt(a)
	a.sent.Store(500_000)
	a.sampleBeforeClose()
	open = false
	if line := p.line(start.Add(2*time.Second), false); !strings.HasSuffix(line, withSocketLabel("sending 1.0 Mbit/s, ETA 6s")) {
		t.Errorf("after response closed the socket: %s", line)
	}
}

func TestUploadRateAfterUnmeasuredAttempt(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"proxy", "unprobed between ticks"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
				p.begin(uploadPhase, 2, 10_000_000)
				defer p.end()
				a := &partTraffic{progress: p}
				p.startAttempt(a)
				a.sent.Store(4_000_000)
				synctest.Sleep(4 * time.Second)
				if path == "proxy" {
					a.setDirect(false)
					if line := p.line(time.Now(), false); !strings.HasSuffix(line, "queue rate 8.0 Mbit/s") {
						t.Fatal(line)
					}
				}
				p.finishAttempt(a, true)
				p.addBytes(4_000_000)
				direct := measuredAttempt(p)
				direct.sent.Store(1_000_000)
				synctest.Sleep(time.Second)
				if line := p.line(time.Now(), false); !strings.HasSuffix(line, withSocketLabel("sending 8.0 Mbit/s, ETA 5s")) {
					t.Errorf("first measured second after unmeasured traffic: %s", line)
				}
			})
		})
	}
}

func TestUploadRateRebasesAtFirstCleanParallelSample(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"ends between ticks", "probe recovers"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
				p.begin(uploadPhase, 2, 10_000_000)
				defer p.end()
				direct := measuredAttempt(p)
				direct.sent.Store(1_000_000)
				synctest.Sleep(2 * time.Second)
				p.line(time.Now(), false)
				other := &partTraffic{progress: p}
				readable := false
				if path == "probe recovers" {
					other.probe = &socketProbe{delivered: func() (int64, bool) { return other.sent.Load(), readable }}
				}
				p.startAttempt(other)
				other.sent.Store(3_000_000)
				direct.sent.Store(2_000_000)
				synctest.Sleep(2 * time.Second)
				if path == "probe recovers" {
					if line := p.line(time.Now(), false); !strings.HasSuffix(line, "queue rate 10.0 Mbit/s") {
						t.Fatal(line)
					}
					readable = true
				} else {
					p.finishAttempt(other, true)
				}
				direct.sent.Store(3_000_000)
				synctest.Sleep(time.Second)
				if line := p.line(time.Now(), false); !strings.HasSuffix(line, "queue rate 9.6 Mbit/s") {
					t.Errorf("first clean snapshot includes an interval of unknown traffic: %s", line)
				}
				direct.sent.Store(4_000_000)
				synctest.Sleep(time.Second)
				if line := p.line(time.Now(), false); !strings.HasSuffix(line, withSocketLabel("sending 8.0 Mbit/s, ETA 3s")) {
					t.Errorf("one clean second after recovery: %s", line)
				}
			})
		})
	}
}

func TestEmptyProxyAttemptKeepsTheMeasuredRateWindow(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 2, 10_000_000)
	defer p.end()
	direct := measuredAttempt(p)
	direct.sent.Store(2_000_000)
	p.line(start.Add(2*time.Second), false)
	empty := &partTraffic{progress: p}
	p.startAttempt(empty)
	empty.setDirect(false)
	if line := p.line(start.Add(4*time.Second), false); !strings.HasSuffix(line, "queue rate 4.0 Mbit/s") {
		t.Fatal(line)
	}
	p.finishAttempt(empty, false)
	direct.sent.Add(1_000_000)
	if line := p.line(start.Add(5*time.Second), false); !strings.HasSuffix(line, withSocketLabel("sending 4.8 Mbit/s, ETA 12s")) {
		t.Errorf("a proxy selection with no traffic discarded measured history: %s", line)
	}
}
