package registry

import (
	"errors"
	"testing"
)

// #1981: an instance template's name is refused as a route unit; such a
// unit starts only when instance control has marked it, so a route's
// restart of it would report success and start nothing.
func TestSetUnitRefusesAnInstanceTemplateName(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: "shop.example.com", Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"carlos-instance@shop.example.com.service", "carlos-instance-rootfs-worker@x.service", "carlos-instance-control.service"} {
		if err := reg.SetUnit("shop.example.com", bad); !errors.Is(err, ErrReservedUnit) {
			t.Fatalf("SetUnit(%q) = %v, want ErrReservedUnit", bad, err)
		}
	}
	if err := reg.SetUnit("shop.example.com", "carlos-app@shop.example.com.service"); err != nil {
		t.Fatalf("a carlos-app unit refused: %v", err)
	}
}
