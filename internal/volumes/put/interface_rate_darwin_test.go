package put

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUploadProgressDarwinInterfaceCounterReadsTransmitBytes(t *testing.T) {
	t.Parallel()
	frame := func(index uint16, rx, tx uint64) []byte {
		const (
			interfaceIndex = 12
			receiveBytes   = 96
			transmitBytes  = 104
		)
		b := make([]byte, unix.SizeofIfMsghdr2)
		binary.NativeEndian.PutUint16(b, uint16(len(b)))
		b[2], b[3] = unix.RTM_VERSION, unix.RTM_IFINFO2
		binary.NativeEndian.PutUint16(b[interfaceIndex:], index)
		binary.NativeEndian.PutUint64(b[receiveBytes:], rx)
		binary.NativeEndian.PutUint64(b[transmitBytes:], tx)
		return b
	}
	const wantTX = 5_000_000_123
	rib := append(frame(3, 8192, 9000), frame(7, 4096, wantTX)...)
	if got, ok := interfaceListTX(rib, 7); !ok || got != wantTX {
		t.Fatalf("interface 7 TX bytes = %d, available = %t", got, ok)
	}
}
