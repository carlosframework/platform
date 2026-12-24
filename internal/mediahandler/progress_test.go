package mediahandler

import (
	"strings"
	"testing"
)

// TestProgressMeter: the percentage grows with ffmpeg's out_time_us, is
// offered only when it has, stays under 100, and nothing ffmpeg can print
// blocks or fails the write.
func TestProgressMeter(t *testing.T) {
	m := newProgressMeter(9000)
	for _, c := range []struct {
		in   string
		want int // -1: nothing offered
	}{
		{"frame=0\nout_time_us=N/A\nprogress=continue\n", -1},
		{"out_time_us=45", -1}, // a line in two writes
		{"00000\n", 50},
		{"out_time_us=4500001\nout_time_us=900000\nout_time_us=-5\n", -1}, // no growth
		{"out_time_us=5400000\nout_time_us=6300000\n", 70},                // the latest wins
		{strings.Repeat("x", 1<<16) + "\nout_time_us=99999999999999999999\n", -1},
		{"out_time_us=" + strings.Repeat("8", maxProgressLine) + "\n", -1},
		{"out_time_us=9223372036854775807\nprogress=end\n", 99},
	} {
		if n, err := m.Write([]byte(c.in)); n != len(c.in) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		got := -1
		select {
		case got = <-m.percent:
		default:
		}
		if got != c.want {
			t.Errorf("after %.40q: %d, want %d", c.in, got, c.want)
		}
	}
}
