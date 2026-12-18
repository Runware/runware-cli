package put

import (
	"bytes"
	"net"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type samplerConn struct {
	net.Conn
	local netip.Addr
}

func (c samplerConn) LocalAddr() net.Addr { return &net.TCPAddr{IP: c.local.AsSlice()} }
func (samplerConn) RemoteAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(198, 51, 100, 1)} }

func TestUploadProgressInterfaceRateIncludesUnrelatedTrafficWithoutChangingETA(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		ticks := make(chan time.Time)
		p := newProgress(&out, false, time.Second, time.Now, ticks)
		local := netip.MustParseAddr("192.0.2.1")
		device := uploadInterface{
			index: 7,
			name:  testInterfaceName,
		}
		var total uint64 = 100_000_000
		var resolves, reads int
		p.resolveInterface = func(addr netip.Addr) (uploadInterface, bool) {
			resolves++
			return device, addr == local
		}
		p.readInterfaceTX = func(d uploadInterface) (uint64, bool) {
			reads++
			return total, d == device
		}
		p.begin(uploadPhase, 1, 4_000_000)
		defer p.end()
		attempt := &partTraffic{progress: p}
		p.startAttempt(attempt)
		attempt.setDirect(true)
		attempt.gotConn(httptrace.GotConnInfo{Conn: samplerConn{local: local}})
		observeReads(attempt)
		synctest.Wait()

		tick := func(after time.Duration, want string) {
			t.Helper()
			synctest.Sleep(after)
			ticks <- time.Now()
			synctest.Wait()
			if line := out.String(); !strings.HasSuffix(line, want+"\n") {
				t.Fatalf("progress = %q, want suffix %q", line, want)
			}
			out.Reset()
		}
		const iface = `source interface "test0" TX (all traffic) 40.0 Mbit/s, `
		total += 10_000_000
		attempt.sent.Add(1_000_000)
		tick(2*time.Second, iface+"sending 4.0 Mbit/s "+socketRateLabel+", ETA 6s")
		total += 5_000_000
		tick(time.Second, iface+"sending 2.7 Mbit/s "+socketRateLabel)
		total += 100_000_000
		tick(100*time.Millisecond, iface+"sending 2.6 Mbit/s "+socketRateLabel)
		if resolves != 1 || reads != 3 {
			t.Errorf("interface lookups = %d, counter reads = %d; want 1 and 3", resolves, reads)
		}
	})
}
