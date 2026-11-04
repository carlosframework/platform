package replicas

import "testing"

func TestHealthyStatus(t *testing.T) {
	for _, code := range []int{-1, 0, 99, 100, 199, 200, 302, 404, 499, 500, 503, 600} {
		want := code == 200 || code == 302 || code == 404 || code == 499
		if HealthyStatus(code) != want {
			t.Errorf("HealthyStatus(%d) != %v", code, want)
		}
	}
}
