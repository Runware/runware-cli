package put

import (
	"encoding/binary"

	"golang.org/x/sys/windows"
)

const (
	socketRateLabel = "(TCP estimate)"
	sioTCPInfo      = windows.IOC_INOUT | windows.IOC_VENDOR | 39
)

func readSocketCounters(fd uintptr, _ int64) (socketCounters, bool) {
	var version [4]byte
	var info [88]byte
	var size uint32
	err := windows.WSAIoctl(windows.Handle(fd), sioTCPInfo, &version[0], uint32(len(version)),
		&info[0], uint32(len(info)), &size, nil, 0)
	if err != nil || size != uint32(len(info)) {
		return socketCounters{}, false
	}
	return windowsTCPCounters(&info)
}

func windowsTCPCounters(info *[88]byte) (socketCounters, bool) {
	// TCP_INFO_v0 (mstcpip.h): BytesInFlight, BytesOut, and BytesRetrans.
	inFlight := uint64(binary.LittleEndian.Uint32(info[28:32]))
	out := binary.LittleEndian.Uint64(info[48:56])
	return socketCounters{
		out:     out,
		pending: inFlight,
		retrans: binary.LittleEndian.Uint32(info[68:72]),
	}, inFlight <= out
}
