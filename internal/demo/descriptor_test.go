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
	for _, tc := range []struct {
		env       map[string]string
		mode, bad bool
	}{
		{env: map[string]string{}},
		{env: map[string]string{"CARLOS_DEMO_FLEET": "demo"}},
		{env: map[string]string{"CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "example.com"}},
		{env: map[string]string{"CARLOS_DEMO_BOX": "1"}, bad: true},
		{env: map[string]string{"CARLOS_DEMO_BOX": "0"}, bad: true},
		{env: map[string]string{"CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "example.com"}, mode: true},
	} {
		c, err := BoxConfig(func(k string) string { return tc.env[k] })
		if (err != nil) != tc.bad || c.BoxMode() != tc.mode {
			t.Fatalf("env %v: config %+v err %v", tc.env, c, err)
		}
	}
}
