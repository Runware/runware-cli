package put

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func interfaceTX(device uploadInterface) (uint64, bool) {
	b, err := route.FetchRIB(unix.AF_UNSPEC, unix.NET_RT_IFLIST2, device.index)
	if err != nil {
		return 0, false
	}
	return interfaceListTX(b, device.index)
}

func interfaceListTX(b []byte, ifaceIndex int) (uint64, bool) {
	var header unix.IfMsghdr2
	const index = unsafe.Offsetof(header.Index)
	const tx = unsafe.Offsetof(header.Data) + unsafe.Offsetof(header.Data.Obytes)
	for len(b) >= 4 {
		n := int(binary.NativeEndian.Uint16(b))
		if n < 4 || n > len(b) {
			break
		}
		if n >= unix.SizeofIfMsghdr2 && b[2] == unix.RTM_VERSION && b[3] == unix.RTM_IFINFO2 &&
			int(binary.NativeEndian.Uint16(b[index:])) == ifaceIndex {
			return binary.NativeEndian.Uint64(b[tx:]), true
		}
		b = b[n:]
	}
	return 0, false
}
