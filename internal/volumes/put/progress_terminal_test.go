package put

import (
	"io"
	"strings"
	"testing"
	"time"
)

func terminalUpload(t *testing.T, tty bool) (*progress, *partTraffic, *lockedBuffer, time.Time) {
	t.Helper()
	start := time.Unix(1000, 0)
	var out lockedBuffer
	p := newProgress(&out, tty, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 4000, 250<<30)
	t.Cleanup(p.end)
	p.files.Store(120)
	p.addBytes(9 << 30)
	attempt := measuredAttempt(p)
	attempt.sent.Store(400_000_000)
	p.mu.Lock()
	p.interfaceLine = ", source interface \"en0\" TX (all traffic) 810.2 Mbit/s"
	p.mu.Unlock()
	return p, attempt, &out, start
}

func TestUploadProgressTerminalKeepsRateAndETA(t *testing.T) {
	t.Parallel()
	p, _, out, start := terminalUpload(t, true)
	p.print(start.Add(4*time.Second), false)
	first := strings.TrimPrefix(out.String(), "\r")
	if len(first) >= 80 || !strings.Contains(first, "9.0 GiB confirmed") || !strings.Contains(first, "sending 800.0 Mbit/s") ||
		!strings.Contains(first, "ETA ") || strings.Contains(first, "TX") {
		t.Fatalf("80-column terminal should keep confirmed bytes, upload speed and ETA: %q", first)
	}
	p.print(start.Add(5*time.Second), true)
	last := strings.TrimSuffix(strings.TrimPrefix(out.String(), "\r"+first+"\r"), "\n")
	if len(last) != len(first) || !strings.HasSuffix(last, " ") || !strings.Contains(last, "confirmed") {
		t.Errorf("short final line did not erase the previous update: %q", last)
	}
}

func TestUploadProgressTerminalResize(t *testing.T) {
	t.Parallel()
	p, a, out, start := terminalUpload(t, true)
	columns := 120
	p.columns = func(io.Writer) int { return columns }
	p.print(start.Add(4*time.Second), false)
	first := strings.TrimPrefix(out.String(), "\r")
	rate, eta, network := strings.Index(first, "sending "), strings.Index(first, "ETA "), strings.Index(first, "TX (all traffic)")
	if len(first) >= columns || !strings.Contains(first, "9.0 GiB confirmed") || rate < 0 || eta <= rate || network <= eta {
		t.Fatalf("120-column terminal lost or reordered the measurements: %q", first)
	}
	columns = 60
	a.sent.Add(100_000_000)
	p.print(start.Add(5*time.Second), false)
	middle := strings.TrimPrefix(out.String(), "\r"+first+"\r")
	if len(middle) >= columns || !strings.Contains(middle, "9.0 GiB confirmed") || !strings.Contains(middle, "upload est. 800.0 Mbit/s") ||
		!strings.Contains(middle, "ETA ") {
		t.Fatalf("60-column terminal lost the byte count, upload estimate or ETA: %q", middle)
	}
	columns = 40
	a.sent.Add(100_000_000)
	p.print(start.Add(6*time.Second), false)
	narrow := strings.TrimPrefix(out.String(), "\r"+first+"\r"+middle+"\r")
	if len(narrow) >= columns || !strings.Contains(narrow, "Mbit/s") || !strings.Contains(narrow, "ETA ") || strings.Contains(narrow, "TX") {
		t.Errorf("resized terminal wrapped or lost the upload rate or ETA: %q", narrow)
	}
}

func TestUploadProgressRedirectKeepsFullLine(t *testing.T) {
	t.Parallel()
	p, _, out, start := terminalUpload(t, false)
	p.print(start.Add(4*time.Second), false)
	full := out.String()
	if !strings.Contains(full, "120/4000 files") || !strings.Contains(full, "TX (all traffic) 810.2 Mbit/s") ||
		!strings.Contains(full, "sending 800.0 Mbit/s") || !strings.Contains(full, "ETA ") || strings.Contains(full, "\r") || !strings.HasSuffix(full, "\n") {
		t.Errorf("redirected output should be a complete plain line: %q", full)
	}
}
