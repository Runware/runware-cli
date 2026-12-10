package put

import (
	"math"
	"net"
	"net/netip"
	"strconv"
	"time"
)

type uploadRoute struct {
	locals    [4]netip.Addr
	ambiguous bool
	selfPeer  bool
}

func (r *uploadRoute) add(local netip.Addr) {
	if r.ambiguous {
		return
	}
	local = local.Unmap()
	if local.IsValid() && !local.IsUnspecified() {
		for i, seen := range r.locals {
			if seen == local {
				return
			}
			if !seen.IsValid() {
				r.locals[i] = local
				return
			}
		}
	}
	r.ambiguous = true
}

type uploadInterface struct {
	index    int
	name     string
	loopback bool
}

func (r uploadRoute) device(resolve func(netip.Addr) (uploadInterface, bool)) uploadInterface {
	var device uploadInterface
	for _, local := range r.locals {
		if !local.IsValid() {
			break
		}
		candidate, ok := resolve(local)
		if !ok || candidate.index == 0 || (device.index != 0 && candidate != device) || (r.selfPeer && !candidate.loopback) {
			return uploadInterface{}
		}
		device = candidate
	}
	return device
}

func interfaceForLocal(local netip.Addr) (uploadInterface, bool) {
	return lookupLocalInterface(local, net.Interfaces, (*net.Interface).Addrs)
}

func lookupLocalInterface(local netip.Addr, list func() ([]net.Interface, error), addresses func(*net.Interface) ([]net.Addr, error)) (uploadInterface, bool) {
	interfaces, err := list()
	if err != nil {
		return uploadInterface{}, false
	}
	return matchInterface(local, interfaces, addresses)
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
			match = uploadInterface{
				index:    iface.Index,
				name:     iface.Name,
				loopback: iface.Flags&net.FlagLoopback != 0,
			}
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
	if route.ambiguous || !route.locals[0].IsValid() {
		return ""
	}
	if m.route != route {
		m.route, m.resolved = route, time.Time{}
	}
	if m.resolved.IsZero() || now.Sub(m.resolved) >= 10*time.Second {
		device := route.device(resolve)
		m.resolved = now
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
			m.line = ", source interface " + strconv.QuoteToASCII(m.device.name) + " TX (all traffic) " + formatSendRate(rate)
		}
	}
	m.sampled, m.previous = now, counter
	if !ok {
		m.device, m.resolved = uploadInterface{}, now
	}
	return m.line
}
