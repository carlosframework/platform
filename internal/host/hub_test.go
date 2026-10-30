package host

import "testing"

func TestHubArmed(t *testing.T) {
	for _, c := range []struct {
		tunnelHost, fleet string
		want              bool
	}{
		{"tunnel.example.com", "", true},
		{"tunnel.example.com", "home", false},
		{"", "", false},
		{"  ", "", false},
	} {
		env := map[string]string{"CARLOS_TUNNEL_HOST": c.tunnelHost, "CARLOS_FLEET": c.fleet}
		if got := hubArmed(func(k string) string { return env[k] }); got != c.want {
			t.Errorf("hubArmed(CARLOS_TUNNEL_HOST=%q, CARLOS_FLEET=%q) = %v, want %v", c.tunnelHost, c.fleet, got, c.want)
		}
	}
}
