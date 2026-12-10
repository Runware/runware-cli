//go:build !darwin && !linux && !windows

package put

const socketRateLabel = "(TCP estimate)"

func readSocketCounters(uintptr, int64) (socketCounters, bool) { return socketCounters{}, false }
