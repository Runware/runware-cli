//go:build darwin || linux

package put

import (
	"errors"
	"testing"
)

func TestUploadProgressUnixSocketCounterKeepsPendingBytes(t *testing.T) {
	t.Parallel()
	const fd = 7
	queued := 1024
	var readErr error
	read := func(socket uintptr) (int, error) {
		if socket != fd {
			t.Fatalf("queue read used socket %d", socket)
		}
		return queued, readErr
	}
	counters, ok := unixSocketCounters(fd, 4096, read)
	if !ok || counters.out != 4096 || counters.pending != 1024 {
		t.Fatalf("socket counters = %+v, available = %t", counters, ok)
	}
	if sent, ok := counters.deliveredSince(socketCounters{}, 4096); !ok || sent != 3072 {
		t.Fatalf("delivered bytes = %d, available = %t", sent, ok)
	}
	queued = -1
	if _, ok := unixSocketCounters(fd, 4096, read); ok {
		t.Fatal("negative queue size was accepted")
	}
	queued = 0
	readErr = errors.New("queue read failed")
	if _, ok := unixSocketCounters(fd, 4096, read); ok {
		t.Fatal("unreadable queue was accepted")
	}
}
