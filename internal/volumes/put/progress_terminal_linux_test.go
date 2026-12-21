package put

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestTerminalColumnsFollowsTerminalResize(t *testing.T) {
	t.Parallel()
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("pseudo-terminal unavailable: %v", err)
	}
	t.Cleanup(func() { _ = pty.Close() })
	for _, width := range []uint16{120, 40} {
		size := unix.Winsize{
			Row: 24,
			Col: width,
		}
		if err := unix.IoctlSetWinsize(int(pty.Fd()), unix.TIOCSWINSZ, &size); err != nil {
			t.Fatal(err)
		}
		if got := terminalColumns(pty); got != int(width) {
			t.Errorf("terminal width = %d, want %d", got, width)
		}
	}
}
