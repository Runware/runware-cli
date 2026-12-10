package put

import "golang.org/x/sys/unix"

func socketQueueSize(fd uintptr) (int, error) {
	return unix.IoctlGetInt(int(fd), unix.TIOCOUTQ)
}
