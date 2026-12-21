//go:build !darwin && !linux && !windows

package put

func interfaceTX(uploadInterface) (uint64, bool) { return 0, false }
