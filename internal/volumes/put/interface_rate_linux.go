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
	scanner := bufio.NewScanner(io.LimitReader(f, 256<<10))
	for scanner.Scan() {
		name, fields, ok := strings.Cut(scanner.Text(), ":")
		if !ok || strings.TrimSpace(name) != device.name {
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
