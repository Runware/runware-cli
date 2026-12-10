package put

import "golang.org/x/sys/unix"

const socketRateLabel = "(TCP ACK estimate)"

func socketQueueSize(fd uintptr) (int, error) {
	return unix.IoctlGetInt(int(fd), unix.TIOCOUTQ)
}
