package put

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http/httptrace"
	"net/netip"
	"sync/atomic"
	"syscall"
	"time"
)

type trackedBody struct {
	io.Reader
	traffic *partTraffic
}

type uploadConn struct {
	net.Conn
	raw     syscall.RawConn
	written atomic.Int64
}

func dialUpload(ctx context.Context, network, address string) (net.Conn, error) {
	d := net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	conn, err := d.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return observeUploadConn(conn), nil
}

func observeUploadConn(conn net.Conn) net.Conn {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return conn
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return conn
	}
	c := &uploadConn{
		Conn: conn,
		raw:  raw,
	}
	if _, ok := c.counters(); !ok {
		return conn
	}
	return c
}

func (c *uploadConn) Write(buf []byte) (int, error) {
	n, err := c.Conn.Write(buf)
	c.written.Add(int64(n))
	return n, err
}

type socketCounters struct {
	out     uint64
	pending uint64
	retrans uint32
}

func (c *uploadConn) counters() (socketCounters, bool) {
	var s socketCounters
	var ok bool
	err := c.raw.Control(func(fd uintptr) { s, ok = readSocketCounters(fd, c.written.Load()) })
	return s, err == nil && ok
}

func sendQueueCounters(written int64, queued int, err error) (socketCounters, bool) {
	if err != nil || queued < 0 {
		return socketCounters{}, false
	}
	return socketCounters{
		out:     uint64(written),
		pending: uint64(queued),
	}, true
}

func (s socketCounters) deliveredSince(start socketCounters, written int64) (int64, bool) {
	if s.out < start.out || written < 0 {
		return 0, false
	}
	out := s.out - start.out
	// Count retransmissions conservatively, relative to this HTTP/1.1 request.
	retrans := uint64(s.retrans - start.retrans)
	if out < retrans || out-retrans <= s.pending {
		return 0, true
	}
	return int64(min(uint64(written), out-retrans-s.pending)), true
}

type socketProbe struct {
	delivered    func() (int64, bool)
	last         int64
	responseSeen bool
}

func (a *partTraffic) recordLocal(local netip.Addr) {
	p := a.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, active := p.attempts[a]; active {
		p.observeLocal(local)
	}
}

func (p *progress) observeLocal(local netip.Addr) {
	before := p.route
	p.route.add(local)
	if before != p.route {
		p.interfaceLine = ""
		select {
		case p.routeChanged <- struct{}{}:
		default:
		}
	}
}

func (a *partTraffic) gotConn(info httptrace.GotConnInfo) {
	p := a.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, active := p.attempts[a]; !active {
		return
	}
	conn := info.Conn
	for {
		t, ok := conn.(*tls.Conn)
		if !ok {
			break
		}
		conn = t.NetConn()
	}
	var local netip.Addr
	if conn != nil {
		if addr, ok := conn.LocalAddr().(*net.TCPAddr); ok {
			local = addr.AddrPort().Addr()
		}
	}
	p.observeLocal(local)
	a.probe = nil
	if c, ok := conn.(*uploadConn); ok {
		startWritten := c.written.Load()
		start, ok := c.counters()
		if !ok {
			return
		}
		a.probe = &socketProbe{delivered: func() (int64, bool) {
			current, ok := c.counters()
			if !ok {
				return 0, false
			}
			return current.deliveredSince(start, c.written.Load()-startWritten)
		}}
	}
}

func (a *partTraffic) sampleBeforeClose() {
	a.progress.mu.Lock()
	defer a.progress.mu.Unlock()
	if _, active := a.progress.attempts[a]; !active {
		return
	}
	if a.probe != nil {
		_, a.probe.responseSeen = a.observed(a.sent.Load())
	}
}

// observed estimates this request's delivered payload, capped at the bytes actually read.
func (a *partTraffic) observed(read int64) (int64, bool) {
	s := a.probe
	if s == nil {
		return 0, false
	}
	if delivered, ok := s.delivered(); ok {
		s.last = max(s.last, min(read, delivered))
		return s.last, true
	}
	return s.last, s.responseSeen
}
