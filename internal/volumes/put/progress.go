package put

import (
	"fmt"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultProgressEvery = 5 * time.Second
	sendRateWindow       = 10 * time.Second
)

type progressPhase uint8

const (
	hashPhase progressPhase = iota
	uploadPhase
)

func (phase progressPhase) String() string {
	if phase == uploadPhase {
		return "uploading"
	}
	return "hashing"
}

type sendSample struct {
	at    time.Time
	bytes int64
}

type sendWindow struct {
	start   time.Time
	samples []sendSample
}

// progress reports files and bytes done: a rewritten line on a terminal, a line per interval otherwise.
type progress struct {
	w     io.Writer
	tty   bool
	every time.Duration
	now   func() time.Time
	tick  <-chan time.Time

	files atomic.Int64
	bytes atomic.Int64

	mu                   sync.Mutex
	phase                progressPhase
	started              time.Time
	filesTot             int
	bytesTot             int64
	width                int
	stop                 chan struct{}
	done                 chan struct{}
	window               sendWindow
	queueWindow          sendWindow
	attempts             map[*partTraffic]struct{}
	finishedQueued       int64
	finishedDelivered    int64
	accepted             int64
	lastVisibleDelivered int64
	seenSocket           bool
	route                uploadRoute
	routeChanged         chan struct{}
	interfaceLine        string

	firstUpload time.Time
	lastUpload  time.Time
	confirmed   int64
}

func newProgress(w io.Writer, tty bool, every time.Duration, now func() time.Time, tick <-chan time.Time) *progress {
	if w == nil {
		return nil
	}
	if every <= 0 {
		every = defaultProgressEvery
	}
	if tty {
		every = min(every, time.Second)
	}
	return &progress{
		w:     w,
		tty:   tty,
		every: every,
		now:   now,
		tick:  tick,
	}
}

// begin starts a phase with its totals, ending the one running.
func (p *progress) begin(phase progressPhase, files int, bytes int64) {
	if p == nil {
		return
	}
	p.end()
	p.mu.Lock()
	p.phase, p.filesTot, p.bytesTot = phase, files, bytes
	p.started = p.now()
	p.routeChanged = nil
	if phase == uploadPhase {
		p.window, p.queueWindow = newSendWindow(p.started), newSendWindow(p.started)
		p.attempts = make(map[*partTraffic]struct{})
		p.finishedQueued, p.finishedDelivered, p.accepted = 0, 0, 0
		p.lastVisibleDelivered, p.seenSocket = 0, false
		p.route, p.interfaceLine = uploadRoute{}, ""
		p.routeChanged = make(chan struct{}, 1)
		if p.firstUpload.IsZero() {
			p.firstUpload = p.started
		}
	}
	p.width = 0
	p.stop = make(chan struct{})
	p.done = make(chan struct{})
	stop, done := p.stop, p.done
	p.mu.Unlock()
	p.files.Store(0)
	p.bytes.Store(0)
	go p.loop(stop, done)
}

func (p *progress) fileDone() {
	if p != nil {
		p.files.Add(1)
	}
}

func (p *progress) reportFile(path string, sent int64, reused bool) {
	if p == nil {
		return
	}
	line := fmt.Sprintf("verified %q (%s sent)", path, formatBytes(sent))
	if reused {
		line = fmt.Sprintf("reused %q (0 B sent)", path)
	}
	_, _ = fmt.Fprintln(p.w, line)
}

func (p *progress) addBytes(n int64) {
	if p != nil {
		p.bytes.Add(n)
	}
}

func (p *progress) startAttempt(a *partTraffic) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts[a] = struct{}{}
}

func (p *progress) finishAttempt(a *partTraffic, success bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.attempts, a)
	queued := a.sent.Load()
	delivered, _ := a.observed(queued)
	p.finishedQueued += queued
	if success {
		p.accepted += queued
		if a.probe != nil {
			delivered = queued
		}
	}
	p.seenSocket = p.seenSocket || a.probe != nil
	p.finishedDelivered += delivered
}

type uploadReading struct {
	delivered, useful  int64
	rate               float64
	queueOnly, pending bool
}

func (p *progress) sample(now time.Time) uploadReading {
	var activeQueued, activeDelivered int64
	var r uploadReading
	for a := range p.attempts {
		queued := a.sent.Load()
		delivered, measured := a.observed(queued)
		activeQueued += queued
		activeDelivered += delivered
		p.seenSocket = p.seenSocket || measured
		r.queueOnly = r.queueOnly || (!measured && queued > 0)
		r.pending = r.pending || (measured && delivered < queued)
	}
	r.delivered = p.finishedDelivered + activeDelivered
	r.useful = p.accepted + activeDelivered
	r.rate = p.window.rate(now, r.delivered)
	queueRate := p.queueWindow.rate(now, p.finishedQueued+activeQueued)
	r.queueOnly = r.queueOnly || !p.seenSocket
	if r.queueOnly {
		r.rate = queueRate
		r.useful = p.accepted + activeQueued
	}
	return r
}

func (p *progress) reportTransfer(success bool) {
	if p == nil {
		return
	}
	if p.confirmed == 0 {
		if success {
			_, _ = fmt.Fprintln(p.w, "transfer: no new bytes to upload")
		}
		return
	}
	elapsed := p.lastUpload.Sub(p.firstUpload)
	display := elapsed
	switch {
	case elapsed >= time.Minute:
		display = elapsed.Round(time.Second)
	case elapsed >= time.Second:
		display = elapsed.Round(100 * time.Millisecond)
	case elapsed >= time.Millisecond:
		display = elapsed.Round(time.Millisecond)
	}
	line := fmt.Sprintf("transfer: %s confirmed in %s", formatBytes(p.confirmed), display)
	if elapsed > 0 {
		line += fmt.Sprintf(", average %s", formatSendRate(float64(p.confirmed)/elapsed.Seconds()))
	}
	_, _ = fmt.Fprintln(p.w, line)
}

// end stops the running phase and prints its last line.
func (p *progress) end() {
	if p == nil {
		return
	}
	p.mu.Lock()
	stop, done := p.stop, p.done
	p.stop, p.done = nil, nil
	p.mu.Unlock()
	if stop == nil {
		return
	}
	now := p.now()
	close(stop)
	<-done
	p.mu.Lock()
	if p.phase == uploadPhase {
		p.lastUpload = now
		p.confirmed += p.bytes.Load()
	}
	p.mu.Unlock()
	p.print(now, true)
}

func (p *progress) loop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	tick := p.tick
	interval := p.every
	if tick == nil {
		if p.phase == uploadPhase {
			interval = min(interval, time.Second)
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		tick = t.C
	}
	nextLine := p.started.Add(p.every)
	var meter interfaceMeter
	sampleInterface := func(now time.Time) {
		p.mu.Lock()
		route := p.route
		p.mu.Unlock()
		line := meter.sample(now, route, interfaceForLocal, interfaceTX)
		p.mu.Lock()
		if p.route == route {
			p.interfaceLine = line
		}
		p.mu.Unlock()
	}
	for {
		select {
		case <-stop:
			return
		case <-p.routeChanged:
			sampleInterface(p.now())
		case at := <-tick:
			now := p.now()
			if p.phase == uploadPhase {
				sampleInterface(now)
			}
			if interval < p.every && at.Before(nextLine) {
				p.mu.Lock()
				p.sample(now)
				p.mu.Unlock()
				continue
			}
			nextLine = nextLine.Add(p.every)
			if !nextLine.After(at) {
				nextLine = at.Add(p.every)
			}
			p.print(now, false)
		}
	}
}

func (p *progress) print(now time.Time, final bool) {
	p.mu.Lock()
	line := p.line(now, final)
	p.mu.Unlock()
	switch {
	case !p.tty:
		_, _ = fmt.Fprintln(p.w, line)
	case final:
		_, _ = fmt.Fprintf(p.w, "\r%-*s\n", p.width, line)
	default:
		p.width = max(p.width, len(line))
		_, _ = fmt.Fprintf(p.w, "\r%-*s", p.width, line)
	}
}

// line is the progress text at now; the caller holds mu.
func (p *progress) line(now time.Time, final bool) string {
	files, done := p.files.Load(), p.bytes.Load()
	s := fmt.Sprintf("%s: %d/%d files, %s of %s", p.phase, files, p.filesTot, formatBytes(done), formatBytes(p.bytesTot))
	if p.phase == uploadPhase {
		s += " confirmed"
	}
	if p.bytesTot > 0 {
		s += fmt.Sprintf(" (%d%%)", done*100/p.bytesTot)
	}
	if p.phase == uploadPhase {
		if final {
			return s
		}
		r := p.sample(now)
		if now.Sub(p.started) < 2*time.Second {
			return s
		}
		moving := r.delivered > p.lastVisibleDelivered
		p.lastVisibleDelivered = r.delivered
		s += p.interfaceLine
		if r.queueOnly {
			s += ", queue rate " + formatSendRate(r.rate)
		} else {
			s += ", sending " + formatSendRate(r.rate) + " " + socketRateLabel
		}
		useful := min(p.bytesTot, max(done, r.useful))
		if left := p.bytesTot - useful; !r.queueOnly && left > 0 && moving && r.rate > 0 {
			if nanos := float64(left) / r.rate * float64(time.Second); nanos < math.MaxInt64 {
				s += fmt.Sprintf(", ETA %s", max(time.Second, time.Duration(nanos).Round(time.Second)))
			}
		} else if left == 0 && done < p.bytesTot {
			s += ", awaiting confirmation"
		} else if !moving && r.pending && !r.queueOnly {
			s += ", waiting for TCP progress"
		}
		return s
	}
	if elapsed := now.Sub(p.started); elapsed >= time.Second && done > 0 {
		rate := float64(done) / elapsed.Seconds()
		s += fmt.Sprintf(", %s/s", formatBytes(int64(rate)))
		if left := p.bytesTot - done; left > 0 {
			s += fmt.Sprintf(", ETA %s", time.Duration(float64(left)/rate*float64(time.Second)).Round(time.Second))
		}
	}
	return s
}

func newSendWindow(start time.Time) sendWindow {
	return sendWindow{
		start:   start,
		samples: []sendSample{{at: start}},
	}
}

// rate measures bytes over the trailing window, keeping one sample per elapsed second.
func (w *sendWindow) rate(now time.Time, sent int64) float64 {
	last := w.samples[len(w.samples)-1]
	if !now.After(w.samples[0].at) {
		return 0
	}
	cutoff := now.Add(-sendRateWindow)
	for len(w.samples) > 1 && !w.samples[1].at.After(cutoff) {
		w.samples = w.samples[1:]
	}
	current := sendSample{
		at:    now,
		bytes: sent,
	}
	base := w.samples[0]
	span := now.Sub(base.at)
	bytes := float64(sent - base.bytes)
	if span > sendRateWindow {
		next := current
		if len(w.samples) > 1 {
			next = w.samples[1]
		}
		// Interpolate the cutoff when it falls between two ticks.
		bytes -= float64(next.bytes-base.bytes) * float64(span-sendRateWindow) / float64(next.at.Sub(base.at))
		span = sendRateWindow
	}
	if now.Sub(w.start)/time.Second > last.at.Sub(w.start)/time.Second {
		w.samples = append(w.samples, current)
	}
	return max(0, bytes/span.Seconds())
}

func formatSendRate(bytesPerSecond float64) string {
	mbit := bytesPerSecond * 8 / 1e6
	if mbit > 0 && mbit < 0.1 {
		return "<0.1 Mbit/s"
	}
	return fmt.Sprintf("%.1f Mbit/s", mbit)
}

// formatBytes writes n with a binary unit.
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
