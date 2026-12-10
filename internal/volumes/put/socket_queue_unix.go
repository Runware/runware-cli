//go:build darwin || linux

package put

func readSocketCounters(fd uintptr, written int64) (socketCounters, bool) {
	queued, err := socketQueueSize(fd)
	if err != nil || queued < 0 {
		return socketCounters{}, false
	}
	return socketCounters{
		out:     uint64(written),
		pending: uint64(queued),
	}, true
}
