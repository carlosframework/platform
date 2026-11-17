package lines

import "testing"

// A test function is measured too: 6 code lines, counted.
func TestLong(t *testing.T) {
	a := 1
	a++
	a++
	_ = a
}

// A short file: not counted as a file.
