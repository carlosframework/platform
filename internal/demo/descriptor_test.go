package demo

import (
	"crypto/rand"
	"testing"
	"time"
)

func TestDemoPolicyFailClosed(t *testing.T) {
	id, _ := NewIdentity(rand.Reader)
	cfg := Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	d := Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := cfg.ValidateBinding(d, "shop", id.App, d.Host, "life", "demo"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][5]string{{"other", id.App, d.Host, "life", "demo"}, {"shop", "shop", d.Host, "life", "demo"}, {"shop", id.App, "nested." + d.Host, "life", "demo"}, {"shop", id.App, d.Host, "other", "demo"}, {"shop", id.App, d.Host, "life", "other"}} {
		if err := cfg.ValidateBinding(d, args[0], args[1], args[2], args[3], args[4]); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	for _, env := range []map[string]string{{}, {"CARLOS_DEMO_FLEET": "demo"}, {"CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "example.com"}} {
		c, err := BoxConfig(func(k string) string { return env[k] })
		if len(env) == 1 {
			if err == nil {
				t.Fatal("partial box config accepted")
			}
		} else if err != nil || c.BoxMode() != (len(env) > 0) {
			t.Fatalf("box config %+v: %v", c, err)
		}
	}
}
