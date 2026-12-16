package domains

import "testing"

// SplitUnderApps is exported for the sign-in gate's console (spec §3.5 step
// 4a), unchanged: the label directly under the apps domain and everything
// before it.
func TestSigninSplitUnderApps(t *testing.T) {
	for _, c := range []struct {
		host, apps, prefix, label string
		ok                        bool
	}{
		{"shop.k3v9qzt.apps.test", "apps.test", "shop", "k3v9qzt", true},
		{"c1.shop.bdq.apps.test", "apps.test", "c1.shop", "bdq", true},
		{"k3v9qzt.apps.test", "apps.test", "", "", false},
		{"shop.k3v9qzt.apps.test", "", "", "", false},
		{"shop.k3v9qzt.other.test", "apps.test", "", "", false},
		{".k3v9qzt.apps.test", "apps.test", "", "", false},
		{"shop..apps.test", "apps.test", "", "", false},
		{"shop.k3v9qztapps.test", "apps.test", "", "", false},
	} {
		prefix, label, ok := SplitUnderApps(c.host, c.apps)
		if prefix != c.prefix || label != c.label || ok != c.ok {
			t.Errorf("SplitUnderApps(%q, %q) = %q, %q, %v; want %q, %q, %v", c.host, c.apps, prefix, label, ok, c.prefix, c.label, c.ok)
		}
	}
}
