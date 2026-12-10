package put

import (
	"strings"
	"testing"
)

func TestUploadProgressLinuxInterfaceCounterReadsTransmitBytes(t *testing.T) {
	t.Parallel()
	const counters = `Inter-| Receive | Transmit
 face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed
 test1: 8192 8 0 0 0 0 0 0 9000 9 0 0 0 0 0 0
 test0: 4096 4 0 0 0 0 0 0 5000000123 12 0 0 0 0 0 0
`
	if got, ok := procNetDevTX(strings.NewReader(counters), testInterfaceName); !ok || got != 5_000_000_123 {
		t.Fatalf("test0 TX bytes = %d, available = %t", got, ok)
	}
}
