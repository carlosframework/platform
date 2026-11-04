package replicas

import "testing"

func TestReplicaRetryAllowed(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "get"} {
		for _, dispatched := range []bool{false, true} {
			for _, started := range []bool{false, true} {
				want := !started && (!dispatched || method == "GET" || method == "HEAD")
				if got := RetryAllowed(method, dispatched, started); got != want {
					t.Errorf("RetryAllowed(%q,%v,%v)=%v want %v", method, dispatched, started, got, want)
				}
			}
		}
	}
}
