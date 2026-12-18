package put

import (
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestUploadProgressWindowsTCPEstimate(t *testing.T) {
	t.Parallel()
	var info [88]byte
	binary.LittleEndian.PutUint64(info[48:], 8000)
	binary.LittleEndian.PutUint32(info[28:], 1000)
	start := socketCounters{}
	estimate := func(written int64) (int64, bool) {
		current, ok := windowsTCPCounters(&info)
		if !ok {
			return 0, false
		}
		return current.deliveredSince(start, written)
	}
	if n, ok := estimate(10000); n != 7000 || !ok {
		t.Fatalf("estimate = %d, supported = %t", n, ok)
	}
	if n, ok := estimate(6900); n != 6900 || !ok {
		t.Fatalf("capped estimate = %d, supported = %t", n, ok)
	}
	binary.LittleEndian.PutUint32(info[28:], 8001)
	if _, ok := estimate(10000); ok {
		t.Fatal("accepted more bytes in flight than sent")
	}
	binary.LittleEndian.PutUint32(info[28:], 1000)
	binary.LittleEndian.PutUint32(info[68:], 1460)
	if n, ok := estimate(10000); n != 5540 || !ok {
		t.Fatalf("estimate after a retransmitted segment = %d, supported = %t", n, ok)
	}
	start, _ = windowsTCPCounters(&info)
	binary.LittleEndian.PutUint64(info[48:], 16000)
	if n, ok := estimate(8000); n != 7000 || !ok {
		t.Fatalf("estimate on reused socket = %d, supported = %t", n, ok)
	}
}

func TestUploadProgressWindowsTCPEstimateOnLoopback(t *testing.T) {
	t.Parallel()
	requireWindowsTCPInfo(t)
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	sender, err := net.DialTCP("tcp4", nil, ln.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sender.Close() })
	peer, err := ln.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	raw, err := sender.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	const payload = 256
	if n, err := sender.Write(make([]byte, payload)); err != nil || n != payload {
		t.Fatalf("write = %d, %v", n, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var n int64
		var ok bool
		if err := raw.Control(func(fd uintptr) {
			var counters socketCounters
			counters, ok = readSocketCounters(fd, payload)
			if ok {
				n, ok = counters.deliveredSince(socketCounters{}, payload)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatal("Windows TCP_INFO_v0 unavailable on loopback")
		}
		if n == payload {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("estimated %d of %d bytes", n, payload)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUploadProgressWindowsShowsEstimateBeforeConfirmation(t *testing.T) {
	t.Parallel()
	requireWindowsTCPInfo(t)
	e := newTestEnv(t)
	path := singleFile(t, e, "upload.bin", patterned(999_968, 1))
	opts := e.options(e.cloud.newVolume("weights", ""), path)
	transport := NewHTTPTransport(nil)
	transport.client.Transport.(*http.Transport).TLSClientConfig = e.cloud.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	opts.Transport = transport
	p := captureProgress(&opts)
	start := time.Now()
	opts.now = func() time.Time { return start.Add(time.Duration(e.skew.Load())) }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	e.cloud.fault = func(partRequest) *fakeFault {
		e.skew.Store(int64(2 * time.Second))
		line, err := p.at(ctx, opts.now())
		if err != nil || !strings.Contains(line, "0 B of ") || !strings.Contains(line, "(TCP estimate)") ||
			strings.Contains(line, "sending 0.0 Mbit/s") {
			t.Errorf("progress before confirmation = %q, error = %v", line, err)
		}
		return nil
	}
	if summary, err := Run(ctx, opts); err != nil || summary.Added != 1 || !strings.Contains(p.String(), "transfer: 976.6 KiB confirmed") {
		t.Fatalf("summary = %+v, error = %v, progress:\n%s", summary, err, p.String())
	}
}

func requireWindowsTCPInfo(t *testing.T) {
	t.Helper()
	if v := windows.RtlGetVersion(); v.MajorVersion < 10 || (v.MajorVersion == 10 && v.BuildNumber < 15063) {
		t.Skip("requires Windows 10 version 1703 or later")
	}
}
