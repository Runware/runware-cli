package put

import (
	"bufio"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

func interfaceTX(device uploadInterface) (uint64, bool) {
	iface, err := net.InterfaceByIndex(device.index)
	if err != nil || iface.Name != device.name {
		return 0, false
	}
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	return procNetDevTX(f, device.name)
}

func procNetDevTX(r io.Reader, ifaceName string) (uint64, bool) {
	scanner := bufio.NewScanner(io.LimitReader(r, 256<<10))
	for scanner.Scan() {
		name, fields, ok := strings.Cut(scanner.Text(), ":")
		if !ok || strings.TrimSpace(name) != ifaceName {
			continue
		}
		values := strings.Fields(fields)
		if len(values) != 16 {
			break
		}
		tx, err := strconv.ParseUint(values[8], 10, 64)
		return tx, err == nil
	}
	return 0, false
}
