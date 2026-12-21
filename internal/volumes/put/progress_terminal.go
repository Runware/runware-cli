package put

import (
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

func terminalColumns(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if columns, _, err := term.GetSize(int(f.Fd())); err == nil && columns > 0 {
			return columns
		}
	}
	return 80
}

type uploadLine struct {
	summary   string
	confirmed string
	network   string
	rate      string
	shortRate string
	state     string
}

func (l uploadLine) render(columns int) string {
	suffix := ""
	if l.state != "" {
		suffix = ", " + l.state
	}
	rate := l.rate + suffix
	if columns == 0 {
		return l.summary + l.network + ", " + rate
	}
	limit := columns - 1
	full := l.summary + ", " + rate
	compact := l.confirmed + ", " + rate
	shortRate := l.shortRate + suffix
	short := l.confirmed + ", " + shortRate
	if l.network != "" {
		shortNetwork := strings.Replace(l.network, ", source interface ", ", src ", 1)
		for _, line := range []string{full + l.network, compact + l.network, compact + shortNetwork, short + shortNetwork} {
			if len(line) <= limit {
				return line
			}
		}
	}
	for _, line := range []string{
		full,
		compact,
		short,
		rate,
		shortRate,
		l.shortRate,
		l.state,
	} {
		if line != "" && len(line) <= limit {
			return line
		}
	}
	return "uploading"
}

func fitProgressText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:max(0, limit)]
}
