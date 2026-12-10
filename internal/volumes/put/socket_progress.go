package put

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptrace"
	"net/netip"
	"sync/atomic"
	"syscall"
	"time"
)

type tracedPartKey struct{}

func (a *partTraffic) trace(ctx context.Context) context.Context {
	if a.progress == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, tracedPartKey{}, a)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:              a.gotConn,
		GotFirstResponseByte: a.checkpointResponse,
	})
}

type uploadConn struct {
	net.Conn
	raw     syscall.RawConn
	written atomic.Int64
	owner   atomic.Pointer[partTraffic]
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
	out     uint64 // Socket writes on Unix; TCP BytesOut before retransmission adjustment on Windows.
	pending uint64 // Unix send queue or Windows BytesInFlight.
	retrans uint32 // Windows BytesRetrans; zero on Unix.
}

func (c *uploadConn) counters() (socketCounters, bool) {
	var s socketCounters
	var ok bool
	err := c.raw.Control(func(fd uintptr) { s, ok = readSocketCounters(fd, c.written.Load()) })
	return s, err == nil && ok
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
	conn         *uploadConn
	delivered    func() (int64, bool)
	last         int64
	responseSeen bool
}

type partRoute uint8

const (
	routeDirect partRoute = iota + 1
	routeProxied
)

func (a *partTraffic) setDirect(direct bool) {
	p := a.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, active := p.attempts[a]; active {
		if direct {
			a.route = routeDirect
		} else {
			a.route = routeProxied
			a.probe = nil
			p.observeLocal(netip.Addr{}, netip.Addr{})
		}
	}
}

func (p *progress) observeLocal(local, peer netip.Addr) {
	before := p.route
	p.route.add(local)
	if local.IsValid() && local.Unmap() == peer.Unmap() {
		p.route.selfPeer = true
	}
	if before != p.route {
		p.interfaceLine = ""
		select {
		case p.routeChanged <- struct{}{}:
		default:
		}
	}
}

func takeUploadConn(info httptrace.GotConnInfo) *uploadConn {
	t, ok := info.Conn.(*tls.Conn)
	if !ok {
		return nil
	}
	if proto := t.ConnectionState().NegotiatedProtocol; proto != "" && proto != "http/1.1" {
		return nil
	}
	c, _ := t.NetConn().(*uploadConn)
	if c != nil {
		if previous := c.owner.Swap(nil); previous != nil {
			previous.finishResponse(c, true)
		}
	}
	return c
}

func (a *partTraffic) gotConn(info httptrace.GotConnInfo) {
	c := takeUploadConn(info)
	p := a.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, active := p.attempts[a]; !active {
		return
	}
	if s := a.probe; s != nil && s.conn != nil {
		s.conn.owner.CompareAndSwap(a, nil)
	}
	a.probe = nil
	var local, peer netip.Addr
	if a.route == routeDirect && info.Conn != nil {
		if addr, ok := info.Conn.LocalAddr().(*net.TCPAddr); ok {
			local = addr.AddrPort().Addr()
		}
		if addr, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
			peer = addr.AddrPort().Addr()
		}
	}
	p.observeLocal(local, peer)
	if a.route != routeDirect || c == nil {
		return
	}
	startWritten := c.written.Load()
	start, ok := c.counters()
	if !ok {
		return
	}
	a.probe = &socketProbe{
		conn: c,
		delivered: func() (int64, bool) {
			current, ok := c.counters()
			if !ok {
				return 0, false
			}
			return current.deliveredSince(start, c.written.Load()-startWritten)
		},
	}
	c.owner.Store(a)
}

func (a *partTraffic) checkpointResponse() {
	a.progress.mu.Lock()
	defer a.progress.mu.Unlock()
	if _, active := a.progress.attempts[a]; !active {
		return
	}
	if s := a.probe; s != nil && s.delivered != nil {
		_, s.responseSeen = a.observed(a.sent.Load())
	}
}

func (a *partTraffic) finishResponse(conn *uploadConn, final bool) {
	a.progress.mu.Lock()
	defer a.progress.mu.Unlock()
	s := a.probe
	if _, active := a.progress.attempts[a]; !active || s == nil || s.delivered == nil || (conn != nil && s.conn != conn) {
		return
	}
	if final {
		_, ok := a.observed(a.sent.Load())
		s.responseSeen = ok || s.responseSeen
	} else {
		s.responseSeen = false
	}
	s.delivered = nil
	if s.conn != nil {
		s.conn.owner.CompareAndSwap(a, nil)
	}
}

// observed estimates this request's delivered payload, capped at the bytes actually read.
func (a *partTraffic) observed(read int64) (int64, bool) {
	s := a.probe
	if s == nil {
		return 0, false
	}
	if s.delivered == nil {
		return s.last, s.responseSeen
	}
	if delivered, ok := s.delivered(); ok {
		s.last = max(s.last, min(read, delivered))
		return s.last, true
	}
	return s.last, false
}
