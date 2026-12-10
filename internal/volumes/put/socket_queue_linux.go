package put

import "golang.org/x/sys/unix"

const socketRateLabel = "(TCP ACK estimate)"

func readSocketCounters(fd uintptr, written int64) (socketCounters, bool) {
	n, err := unix.IoctlGetInt(int(fd), unix.TIOCOUTQ)
	return sendQueueCounters(written, n, err)
}
