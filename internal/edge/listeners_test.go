package edge

import (
	"fmt"
	"net"
	"strings"
	"testing"
)

func TestListenAddrNormalizesEmpty(t *testing.T) {
	for _, c := range []struct{ flag, def, want string }{
		{"", ":http", ":http"},
		{"", ":https", ":https"},
		{"127.0.0.1:8080", ":http", "127.0.0.1:8080"},
	} {
		if got := listenAddr(c.flag, c.def); got != c.want {
			t.Errorf("listenAddr(%q, %q) = %q, want %q", c.flag, c.def, got, c.want)
		}
	}
}

func TestListenNamesTheListenerOnFailure(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ln, err := listen("http", held.Addr().String(), ":http")
	if err == nil {
		ln.Close()
		t.Fatal("listen on a held address succeeded")
	}
	if want := "edge: http listener 127.0.0.1:"; !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("error = %q, want prefix %q", err, want)
	}
}

func TestListenersLineGivesBoundAddresses(t *testing.T) {
	h, err := listen("http", "127.0.0.1:0", ":http")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s, err := listen("https", "127.0.0.1:0", ":https")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got := listenersLine(h, "127.0.0.1:0", s, "127.0.0.1:0")
	want := fmt.Sprintf("edge: listeners: bound http %s and https %s itself (flags %q %q)",
		h.Addr(), s.Addr(), "127.0.0.1:0", "127.0.0.1:0")
	if got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
	if strings.Contains(got, ":0 ") {
		t.Fatalf("line shows an unallocated port: %q", got)
	}
}

func TestListenersLineDevForm(t *testing.T) {
	h, err := listen("http", "127.0.0.1:0", ":http")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	got := listenersLine(h, "127.0.0.1:0", nil, "")
	want := fmt.Sprintf("edge: listeners: bound http %s itself (dev mode; flag %q)", h.Addr(), "127.0.0.1:0")
	if got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
}
