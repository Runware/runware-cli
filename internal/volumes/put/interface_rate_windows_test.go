package put

import (
	"errors"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func TestUploadProgressWindowsInterfaceCounterReadsMatchingTransmitOctets(t *testing.T) {
	t.Parallel()
	device := uploadInterface{
		index: 7,
		name:  testInterfaceName,
	}
	var readErr error
	alias := device.name
	const wantTX = 5_000_000_123
	get := func(level uint32, row *windows.MibIfRow2) error {
		if level != windows.MibIfEntryNormal || row.InterfaceIndex != uint32(device.index) {
			t.Fatalf("interface lookup = level %d, index %d", level, row.InterfaceIndex)
		}
		row.InOctets = 4096
		row.OutOctets = wantTX
		copy(row.Alias[:], utf16.Encode([]rune(alias)))
		return readErr
	}
	check := func(want uint64, available bool) {
		t.Helper()
		got, ok := windowsInterfaceTX(device, get)
		if got != want || ok != available {
			t.Fatalf("TX bytes = %d, %t; want %d, %t", got, ok, want, available)
		}
	}
	check(wantTX, true)
	alias = "test1"
	check(0, false)
	alias = device.name
	readErr = errors.New("interface lookup failed")
	check(0, false)
	readErr = nil
	check(wantTX, true)
}
