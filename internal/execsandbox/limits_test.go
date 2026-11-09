package execsandbox

import (
	"os"
	"testing"
)

func TestKernelMemoryHigh(t *testing.T) {
	page := int64(os.Getpagesize())
	for _, test := range []struct{ expected, want int64 }{
		{0, 0}, {page, page}, {7 * page, 7 * page}, {7*page + 1, 7 * page}, {8*page - 1, 7 * page},
		{271790892, 271790892 / page * page}, {996566625, 996566625 / page * page},
	} {
		if got := KernelMemoryHigh(test.expected); got != test.want {
			t.Fatalf("high=%d page=%d got=%d want=%d", test.expected, page, got, test.want)
		}
	}
}
