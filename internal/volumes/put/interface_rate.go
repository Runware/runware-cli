package put

import (
	"math"
	"net"
	"net/netip"
	"strconv"
	"time"
)

type uploadRoute struct {
	local     netip.Addr
	ambiguous bool
}

func (r *uploadRoute) add(local netip.Addr) {
	local = local.Unmap()
	if !local.IsValid() || local.IsUnspecified() || (r.local.IsValid() && r.local != local) {
		r.ambiguous = true
	}
	r.local = local
}

type uploadInterface struct {
	index int
	name  string
}

func interfaceForLocal(local netip.Addr) (uploadInterface, bool) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return uploadInterface{}, false
	}
	return matchInterface(local, interfaces, (*net.Interface).Addrs)
}

func matchInterface(local netip.Addr, interfaces []net.Interface, addresses func(*net.Interface) ([]net.Addr, error)) (uploadInterface, bool) {
	if len(interfaces) > 256 {
		return uploadInterface{}, false
	}
	var match uploadInterface
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || (local.Zone() != "" && local.Zone() != iface.Name) {
			continue
		}
		addrs, err := addresses(&iface)
		if err != nil {
			return uploadInterface{}, false
		}
		for _, a := range addrs {
			ip, ok := a.(*net.IPNet)
			if !ok || !ip.IP.Equal(local.AsSlice()) {
				continue
			}
			if iface.Flags&net.FlagPointToPoint != 0 || (match.index != 0 && match.index != iface.Index) {
				return uploadInterface{}, false
			}
			match = uploadInterface{index: iface.Index, name: iface.Name}
		}
	}
	return match, match.index != 0
}

type interfaceMeter struct {
	route             uploadRoute
	device            uploadInterface
	resolved, sampled time.Time
	base, previous    uint64
	active            bool
	window            sendWindow
	line              string
}

func (m *interfaceMeter) sample(now time.Time, route uploadRoute, resolve func(netip.Addr) (uploadInterface, bool), read func(uploadInterface) (uint64, bool)) string {
	if route.ambiguous || !route.local.IsValid() {
		return ""
	}
	if m.route != route {
		*m = interfaceMeter{route: route}
	}
	if m.resolved.IsZero() || now.Sub(m.resolved) >= 10*time.Second {
		device, ok := resolve(route.local)
		m.resolved = now
		if !ok {
			device = uploadInterface{}
		}
		if device != m.device {
			m.device, m.sampled, m.line = device, time.Time{}, ""
		}
	}
	if m.device.index == 0 {
		return ""
	}
	// Leave room for jitter between one-second progress ticks.
	if !m.sampled.IsZero() && now.Sub(m.sampled) < 750*time.Millisecond {
		return m.line
	}
	counter, ok := read(m.device)
	if !ok || m.sampled.IsZero() || counter < m.previous || counter-m.base > math.MaxInt64 {
		m.window = newSendWindow(now)
		m.base, m.line, m.active = counter, "", false
	} else {
		rate := m.window.rate(now, int64(counter-m.base))
		m.active = m.active || counter > m.previous
		if m.active {
			m.line = ", interface " + strconv.QuoteToASCII(m.device.name) + " TX (all traffic) " + formatSendRate(rate)
		}
	}
	m.sampled, m.previous = now, counter
	if !ok {
		m.device, m.resolved = uploadInterface{}, now
	}
	return m.line
}
