//go:build darwin || linux

package put

const socketRateLabel = "(TCP ACK estimate)"

func readSocketCounters(fd uintptr, written int64) (socketCounters, bool) {
	return unixSocketCounters(fd, written, socketQueueSize)
}

func unixSocketCounters(fd uintptr, written int64, queueSize func(uintptr) (int, error)) (socketCounters, bool) {
	queued, err := queueSize(fd)
	if err != nil || queued < 0 {
		return socketCounters{}, false
	}
	return socketCounters{
		out:     uint64(written),
		pending: uint64(queued),
	}, true
}
