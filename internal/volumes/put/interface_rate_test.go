package put

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testInterfaceName = "test0"

func TestUploadProgressInterfaceCounterReflectsLoopbackTraffic(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != goosLinux && runtime.GOOS != goosWindows && runtime.GOOS != goosDarwin {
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

func TestUploadProgressInterfaceRateResetsOnMissingOrDecreasingCounters(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	local := netip.MustParseAddr("192.0.2.1")
	var route uploadRoute
	route.add(local)
	var m interfaceMeter
	resolve := func(addr netip.Addr) (uploadInterface, bool) {
		return uploadInterface{
			index: 7,
			name:  testInterfaceName,
		}, addr == local
	}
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
	unreadableIndex := -1
	lookupErr := errors.New("interface lookup failed")
	addresses := func(iface *net.Interface) ([]net.Addr, error) {
		if iface.Index == unreadableIndex {
			return nil, lookupErr
		}
		return []net.Addr{&net.IPNet{IP: net.IP(local.AsSlice())}}, nil
	}
	one := net.Interface{
		Index: 7,
		Name:  testInterfaceName,
		Flags: net.FlagUp,
	}
	two := net.Interface{
		Index: 8,
		Name:  "test1",
		Flags: net.FlagUp,
	}
	if got, ok := matchInterface(local, []net.Interface{one}, addresses); !ok || got.index != one.Index || got.name != one.Name || got.loopback {
		t.Fatalf("single interface = %+v, %t", got, ok)
	}
	loopback := one
	loopback.Flags |= net.FlagLoopback
	if got, ok := matchInterface(local, []net.Interface{loopback}, addresses); !ok || !got.loopback {
		t.Fatalf("loopback interface = %+v, %t", got, ok)
	}
	if _, ok := matchInterface(local, []net.Interface{one, two}, addresses); ok {
		t.Fatal("address belongs to two interfaces")
	}
	tunnel := one
	tunnel.Flags |= net.FlagPointToPoint
	if _, ok := matchInterface(local, []net.Interface{tunnel}, addresses); ok {
		t.Fatal("tunnel address identified as physical egress")
	}
	t.Run("down interface", func(t *testing.T) {
		down := one
		down.Flags &^= net.FlagUp
		if got, ok := matchInterface(local, []net.Interface{down}, addresses); ok {
			t.Fatalf("down interface selected %+v", got)
		}
		if got, ok := matchInterface(local, []net.Interface{down, two}, addresses); !ok || got.index != two.Index {
			t.Fatalf("up interface alongside a down match = %+v, %t", got, ok)
		}
	})
	t.Run("IPv6 zone", func(t *testing.T) {
		scoped := netip.MustParseAddr("fe80::1").WithZone(one.Name)
		scopedAddresses := func(*net.Interface) ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: net.IP(scoped.AsSlice())}}, nil
		}
		if got, ok := matchInterface(scoped, []net.Interface{two}, scopedAddresses); ok {
			t.Fatalf("zone mismatch selected %+v", got)
		}
		if got, ok := matchInterface(scoped, []net.Interface{two, one}, scopedAddresses); !ok || got.index != one.Index {
			t.Fatalf("interface in matching zone = %+v, %t", got, ok)
		}
	})
	t.Run("unreadable addresses after a match", func(t *testing.T) {
		unreadableIndex = two.Index
		t.Cleanup(func() { unreadableIndex = -1 })
		if got, ok := matchInterface(local, []net.Interface{one, two}, addresses); ok {
			t.Fatalf("incomplete lookup selected %+v", got)
		}
	})
	t.Run("interface enumeration error", func(t *testing.T) {
		var listErr error
		list := func() ([]net.Interface, error) { return []net.Interface{one}, listErr }
		reads := 0
		lookup := func(iface *net.Interface) ([]net.Addr, error) {
			reads++
			return addresses(iface)
		}
		if got, ok := lookupLocalInterface(local, list, lookup); !ok || got.index != one.Index {
			t.Fatalf("enumerated interface = %+v, %t", got, ok)
		}
		listErr = lookupErr
		if got, ok := lookupLocalInterface(local, list, lookup); ok || reads != 1 {
			t.Fatalf("partial interface list selected %+v, %t; total address reads = %d", got, ok, reads)
		}
	})
	t.Run("interface count", func(t *testing.T) {
		interfaces := make([]net.Interface, 257)
		for i := range interfaces {
			interfaces[i] = net.Interface{
				Index: i + 1,
				Name:  "test" + strconv.Itoa(i),
				Flags: net.FlagUp,
			}
		}
		reads := 0
		oneAddress := func(iface *net.Interface) ([]net.Addr, error) {
			reads++
			if iface.Index != 256 {
				return nil, nil
			}
			return addresses(iface)
		}
		if got, ok := matchInterface(local, interfaces[:256], oneAddress); !ok || got.index != 256 {
			t.Fatalf("lookup at the limit = %+v, %t", got, ok)
		}
		reads = 0
		if got, ok := matchInterface(local, interfaces, oneAddress); ok || reads != 0 {
			t.Fatalf("lookup over the limit = %+v, %t, address reads = %d", got, ok, reads)
		}
	})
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
	proxy := &url.URL{
		Scheme: "http",
		Host:   "example.com",
	}
	got, err := traceUploadProxy(http.ProxyURL(proxy))(req)
	if err != nil || got != proxy {
		t.Fatalf("proxy selection changed: %v, %v", got, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.observeLocal(netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"))
	if !p.route.ambiguous || p.interfaceLine != "" {
		t.Fatal("proxied connection exposed an interface rate")
	}
}

func TestUploadProgressKeepsTheRateForAliasesOnOneSourceInterface(t *testing.T) {
	t.Parallel()
	first := netip.MustParseAddr("192.0.2.1")
	second := netip.MustParseAddr("2001:db8::1")
	third := netip.MustParseAddr("192.0.2.3")
	device := uploadInterface{
		index: 7,
		name:  testInterfaceName,
	}
	other := uploadInterface{
		index: 8,
		name:  "test1",
	}
	resolve := func(addr netip.Addr) (uploadInterface, bool) {
		switch addr {
		case first, second:
			return device, true
		case third:
			return other, true
		default:
			return uploadInterface{}, false
		}
	}
	var reads int
	read := func(got uploadInterface) (uint64, bool) {
		reads++
		return uint64(reads * 125_000), got == device
	}
	var meter interfaceMeter
	var route uploadRoute
	route.add(first)
	start := time.Unix(1000, 0)
	if line := meter.sample(start, route, resolve, read); line != "" {
		t.Fatalf("baseline = %q", line)
	}
	duplicate := route
	duplicate.add(netip.MustParseAddr("::ffff:192.0.2.1"))
	if duplicate != route {
		t.Fatal("IPv4-mapped source counted as a second address")
	}
	route.add(second)
	if line := meter.sample(start.Add(time.Second), route, resolve, read); line != `, source interface "test0" TX (all traffic) 1.0 Mbit/s` {
		t.Fatalf("same-device rate = %q", line)
	}
	route.add(third)
	if line := meter.sample(start.Add(2*time.Second), route, resolve, read); line != "" || reads != 2 {
		t.Fatalf("different source interfaces: line = %q, reads = %d", line, reads)
	}
}

func TestUploadProgressBoundsDistinctSourceAddresses(t *testing.T) {
	t.Parallel()
	var route uploadRoute
	addr := netip.MustParseAddr("192.0.2.1")
	for range route.locals {
		route.add(addr)
		addr = addr.Next()
	}
	if route.ambiguous {
		t.Fatal("route under the source-address limit was discarded")
	}
	route.add(addr)
	if !route.ambiguous {
		t.Fatal("route over the source-address limit was retained")
	}
}

type interfacePeerConn struct {
	net.Conn
	local netip.Addr
	peer  netip.Addr
}

func (c interfacePeerConn) LocalAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(c.local, 1234))
}

func (c interfacePeerConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(c.peer, 443))
}

func TestUploadProgressSelfPeerRequiresLoopbackInterface(t *testing.T) {
	t.Parallel()
	local := netip.MustParseAddr("192.0.2.1")
	p := newProgress(io.Discard, false, time.Second, time.Now, make(chan time.Time))
	p.begin(uploadPhase, 1, 100)
	defer p.end()
	a := &partTraffic{progress: p}
	p.startAttempt(a)
	a.setDirect(true)
	observe := func(peer netip.Addr) uploadRoute {
		a.gotConn(httptrace.GotConnInfo{Conn: interfacePeerConn{
			local: local,
			peer:  peer,
		}})
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.route
	}
	device := uploadInterface{
		index: 7,
		name:  testInterfaceName,
	}
	resolve := func(addr netip.Addr) (uploadInterface, bool) { return device, addr == local }
	if got := observe(local.Next()).device(resolve); got != device {
		t.Fatalf("distinct peer lost its source interface: %+v", got)
	}
	route := observe(local)
	if got := route.device(resolve); got.index != 0 {
		t.Fatalf("self connection used non-loopback source interface %+v", got)
	}
	device.loopback = true
	if got := route.device(resolve); got != device {
		t.Fatalf("self connection on a loopback interface = %+v", got)
	}
}
