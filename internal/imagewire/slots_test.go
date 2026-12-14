package imagewire

import "testing"

func TestSlotsFrom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		env        string
		ncpu, want int
	}{
		{"", 2, 1}, {"", 8, 4}, {"", 1, 1}, {"", 0, 1},
		{"0", 8, 4}, {"-1", 8, 4}, {"abc", 8, 4}, {"3", 8, 3}, {" 3\n", 2, 3},
	} {
		got := SlotsFrom(func(name string) string {
			if name != "CARLOS_IMAGE_SLOTS" {
				t.Fatalf("read %s", name)
			}
			return c.env
		}, c.ncpu)
		if got != c.want {
			t.Errorf("SlotsFrom(%q, %d) = %d, want %d", c.env, c.ncpu, got, c.want)
		}
	}
}
