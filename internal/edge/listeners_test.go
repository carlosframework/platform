package edge

import (
	"fmt"
	"net"
	"strings"
	"sync"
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
	got := listenersLine(h, "127.0.0.1:0", "inherited from systemd", s, "127.0.0.1:0", "bound itself")
	want := fmt.Sprintf("edge: listeners: http %s inherited from systemd, https %s bound itself (flags %q %q)",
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
	got := listenersLine(h, "127.0.0.1:0", "bound itself", nil, "", "")
	want := fmt.Sprintf("edge: listeners: http %s bound itself (dev mode; flag %q)", h.Addr(), "127.0.0.1:0")
	if got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
}

// groupAdmission is an HAAdmission that says whether its box is a group
// member, as the agent's fixedAdmission does.
type groupAdmission struct {
	HAAdmission
	member bool
}

func (g groupAdmission) GroupMember() bool { return g.member }

// Ruling R16: only a hub (tunnels armed, not a group member) keeps its
// listeners in the unit's store. An admission without GroupMember, or
// none, is not a member.
func TestStoresListenersOnHubOnly(t *testing.T) {
	for _, c := range []struct {
		name      string
		tunnels   bool
		admission HAAdmission
		want      bool
	}{
		{"hub, no admission", true, nil, true},
		{"hub, admission without GroupMember", true, struct{ HAAdmission }{}, true},
		{"hub, not a group member", true, groupAdmission{member: false}, true},
		{"group member with tunnels armed", true, groupAdmission{member: true}, false},
		{"no tunnels", false, nil, false},
		{"no tunnels, not a member", false, groupAdmission{member: false}, false},
		{"no tunnels, group member", false, groupAdmission{member: true}, false},
	} {
		if got := storesListeners(c.tunnels, c.admission); got != c.want {
			t.Errorf("%s: storesListeners = %v, want %v", c.name, got, c.want)
		}
	}
}

// The listeners a box binds go to the store only when it asks (a hub);
// otherwise nothing is sent, and the startup line says the box is not a
// hub. Inherited listeners are used either way.
func TestPublicListenersStoreOnlyOnHub(t *testing.T) {
	for _, hub := range []bool{true, false} {
		t.Run(fmt.Sprintf("hub=%v", hub), func(t *testing.T) {
			var mu sync.Mutex
			var stored []string
			inherited := &InheritedListeners{byName: map[string]net.Listener{}, store: func(name string, _ net.Listener) error {
				mu.Lock()
				defer mu.Unlock()
				stored = append(stored, name)
				return nil
			}}
			httpLn, httpsLn, line, err := PublicListeners(inherited, "127.0.0.1:0", "127.0.0.1:0", hub)
			if err != nil {
				t.Fatal(err)
			}
			httpLn.Close()
			httpsLn.Close()
			want, how := 0, "bound itself, not kept by systemd (not a hub)"
			if hub {
				want, how = 2, "bound itself, kept by systemd"
			}
			if len(stored) != want || strings.Count(line, how) != 2 {
				t.Fatalf("stored %v, line %q; want %d stored, both %q", stored, line, want, how)
			}
		})
	}
	t.Run("inherited, not a hub", func(t *testing.T) {
		held, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		inherited := &InheritedListeners{byName: map[string]net.Listener{"https": held}, store: func(name string, _ net.Listener) error {
			t.Errorf("stored %s on a box that is not a hub", name)
			return nil
		}}
		httpLn, httpsLn, line, err := PublicListeners(inherited, "127.0.0.1:0", "127.0.0.1:0", false)
		if err != nil {
			t.Fatal(err)
		}
		defer httpLn.Close()
		defer httpsLn.Close()
		if httpsLn != held || !strings.Contains(line, "https "+held.Addr().String()+" inherited from systemd") {
			t.Fatalf("the inherited https listener was not used: %q", line)
		}
	})
}

// Fable M3: dev mode closes the inherited listeners it never serves, so
// one on its own port does not make its bind fail.
func TestDevListenerClosesInherited(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	agent := &InheritedListeners{byName: map[string]net.Listener{"http": held}}
	own := &InheritedListeners{byName: map[string]net.Listener{"https": other}}
	ln, err := devListener(held.Addr().String(), own, agent, nil)
	if err != nil {
		t.Fatalf("dev mode could not bind the inherited listener's port: %v", err)
	}
	defer ln.Close()
	if len(agent.byName) != 0 || len(own.byName) != 0 {
		t.Fatalf("still held: %v %v", agent.byName, own.byName)
	}
	if c, err := net.Dial("tcp", other.Addr().String()); err == nil {
		c.Close()
		t.Fatal("an inherited listener dev mode does not use is still open")
	}
}
