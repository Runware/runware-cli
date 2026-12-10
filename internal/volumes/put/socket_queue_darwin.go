package put

import "golang.org/x/sys/unix"

const socketRateLabel = "(TCP ACK estimate)"

func readSocketCounters(fd uintptr, written int64) (socketCounters, bool) {
	n, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_NWRITE)
	return sendQueueCounters(written, n, err)
}
