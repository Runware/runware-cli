package put

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestUploadProgressInterfaceCounterReflectsLoopbackTraffic(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != goosWindows && runtime.GOOS != "darwin" {
		t.Skip("no native interface counters")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	lc := net.ListenConfig{}
	listener, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := peer.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	device, ok := interfaceForLocal(conn.LocalAddr().(*net.TCPAddr).AddrPort().Addr())
	if !ok {
		t.Fatal("loopback interface not found")
	}
	before, ok := interfaceTX(device)
	if !ok {
		t.Fatal("loopback counter unavailable")
	}
	const size = 32 << 10
	read := make(chan error, 1)
	go func() {
		_, err := io.CopyN(io.Discard, peer, size)
		read <- err
	}()
	if _, err := io.Copy(conn, bytes.NewReader(make([]byte, size))); err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatal(err)
	}
	for {
		after, ok := interfaceTX(device)
		if ok && after >= before && after-before >= size {
			return
		}
		select {
		case <-ctx.Done():
			if runtime.GOOS == goosWindows && ok && before == 0 && after == 0 {
				t.Skip("this Windows loopback adapter does not account for transmitted bytes")
			}
			t.Fatalf("loopback TX before %d, after %d, available %t", before, after, ok)
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func TestUploadProgressInterfaceRateIncludesUnrelatedTrafficWithoutChangingETA(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	p := newProgress(io.Discard, false, time.Second, func() time.Time { return start }, make(chan time.Time))
	p.begin(uploadPhase, 1, 4_000_000)
	defer p.end()
	attempt := measuredAttempt(p)
	route := uploadRoute{local: netip.MustParseAddr("192.0.2.1")}
	var meter interfaceMeter
	var total uint64 = 100_000_000
	var resolves, reads int
	resolve := func(netip.Addr) (uploadInterface, bool) {
		resolves++
		return uploadInterface{index: 7, name: "test0"}, true
	}
	read := func(uploadInterface) (uint64, bool) {
		reads++
		return total, true
	}
	check := func(elapsed time.Duration, want string) {
		t.Helper()
		now := start.Add(elapsed)
		p.interfaceLine = meter.sample(now, route, resolve, read)
		if line := p.line(now, false); !strings.HasSuffix(line, want) {
			t.Fatalf("at %s: %s, want suffix %s", elapsed, line, want)
		}
	}
	check(0, "confirmed (0%)")
	total += 10_000_000
	attempt.sent.Add(1_000_000)
	check(2*time.Second, `interface "test0" TX (all traffic) 40.0 Mbit/s, sending 4.0 Mbit/s `+socketRateLabel+", ETA 6s")
	total += 5_000_000
	check(3*time.Second, `interface "test0" TX (all traffic) 40.0 Mbit/s, sending 2.7 Mbit/s `+socketRateLabel)
	_ = meter.sample(start.Add(3100*time.Millisecond), route, resolve, read)
	if resolves != 1 || reads != 3 {
		t.Fatalf("interface lookups = %d, counter reads = %d", resolves, reads)
	}
}

func TestUploadProgressInterfaceRateResetsOnMissingOrDecreasingCounters(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	route := uploadRoute{local: netip.MustParseAddr("192.0.2.1")}
	var m interfaceMeter
	resolve := func(netip.Addr) (uploadInterface, bool) { return uploadInterface{index: 7, name: "test0"}, true }
	check := func(second int, n uint64, ok bool, want string) {
		t.Helper()
		line := m.sample(start.Add(time.Duration(second)*time.Second), route, resolve, func(uploadInterface) (uint64, bool) { return n, ok })
		if (want == "" && line != "") || (want != "" && !strings.HasSuffix(line, want)) {
			t.Fatalf("at %ds: %q, want %q", second, line, want)
		}
	}
	check(0, 1000, true, "")
	check(1, 1_001_000, true, "8.0 Mbit/s")
	check(2, 10, true, "")
	check(3, 125_010, true, "1.0 Mbit/s")
	check(4, 0, false, "")
	check(5, 1<<40, true, "")
	check(14, 1<<40, true, "")
	check(15, (1<<40)+125_000, true, "1.0 Mbit/s")
	route.add(netip.MustParseAddr("192.0.2.2"))
	check(16, (1<<40)+250_000, true, "")
}

func TestUploadProgressInterfaceIdentificationRefusesAmbiguousAndTunnelAddresses(t *testing.T) {
	t.Parallel()
	local := netip.MustParseAddr("192.0.2.1")
	addresses := func(*net.Interface) ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.IP(local.AsSlice())}}, nil
	}
	one := net.Interface{Index: 7, Name: "test0", Flags: net.FlagUp}
	two := net.Interface{Index: 8, Name: "test1", Flags: net.FlagUp}
	if got, ok := matchInterface(local, []net.Interface{one}, addresses); !ok || got.index != 7 {
		t.Fatalf("single interface = %+v, %t", got, ok)
	}
	if _, ok := matchInterface(local, []net.Interface{one, two}, addresses); ok {
		t.Fatal("address belongs to two interfaces")
	}
	one.Flags |= net.FlagPointToPoint
	if _, ok := matchInterface(local, []net.Interface{one}, addresses); ok {
		t.Fatal("tunnel address identified as physical egress")
	}
	var route uploadRoute
	route.add(netip.Addr{})
	route.add(local)
	if !route.ambiguous {
		t.Fatal("unidentified or proxied route became unambiguous")
	}
}

func TestUploadProgressHidesInterfaceForProxies(t *testing.T) {
	t.Parallel()
	p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
	p.begin(uploadPhase, 1, 100)
	defer p.end()
	a := &partTraffic{progress: p}
	p.startAttempt(a)
	ctx := context.WithValue(t.Context(), tracedPartKey{}, a)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &url.URL{Scheme: "http", Host: "example.com"}
	got, err := traceUploadProxy(http.ProxyURL(proxy))(req)
	if err != nil || got != proxy {
		t.Fatalf("proxy selection changed: %v, %v", got, err)
	}
	a.recordLocal(netip.MustParseAddr("192.0.2.1"))
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.route.ambiguous || p.interfaceLine != "" {
		t.Fatal("proxied connection exposed an interface rate")
	}
}
