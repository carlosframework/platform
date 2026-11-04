package boxroles

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type roleStore struct {
	release.Store
	bodies map[string]string
	gets   []string
	fail   string
}

func (s *roleStore) Get(_ context.Context, k string) ([]byte, string, error) {
	s.gets = append(s.gets, k)
	if k == s.fail {
		return nil, "", errors.New("unreadable")
	}
	b, ok := s.bodies[k]
	if !ok {
		return nil, "", os.ErrNotExist
	}
	return []byte(b), "", nil
}
func TestRolePrecedence(t *testing.T) {
	for _, tc := range []struct {
		own, region string
		want        Role
	}{
		{`{"role":"serve"}`, `{"role":"drain"}`, Serve},
		{"", `{"role":"platform"}`, Platform}, {"", "", Serve},
	} {
		s := &roleStore{bodies: map[string]string{}}
		if tc.own != "" {
			s.bodies["control/box-roles/box.json"] = tc.own
		}
		if tc.region != "" {
			s.bodies["control/box-roles/@region-ie.json"] = tc.region
		}
		got, err := Read(context.Background(), s, "box", "ie")
		if err != nil || got != tc.want || len(s.gets) != 2 {
			t.Fatalf("role=%s err=%v gets=%v", got, err, s.gets)
		}
	}
}
func TestRoleUnreadableIsClosed(t *testing.T) {
	for _, bad := range []string{`{"role":"booting"}`, `{"role":false}`, `{"role":"serve","extra":1}`, `null`, `{}`, `{"role":"serve","by":null}`, `{"role":"serve","at":false}`, `{"role":"serve"} {}`, strings.Repeat(" ", 4097), `{"role":"serve","role":"drain"}`} {
		s := &roleStore{bodies: map[string]string{"control/box-roles/@region-ie.json": bad, "control/box-roles/box.json": `{"role":"serve"}`}}
		if _, err := Read(context.Background(), s, "box", "ie"); err == nil {
			t.Errorf("accepted %q", bad)
		}
		if len(s.gets) != 2 {
			t.Fatalf("reads %v", s.gets)
		}
	}
	s := &roleStore{fail: "control/box-roles/box.json"}
	if _, err := Read(context.Background(), s, "box", "ie"); err == nil {
		t.Fatal("unreadable served")
	}
	if len(s.gets) != 2 {
		t.Fatalf("partial errors charged: %v", s.gets)
	}
}
func TestRoleKeys(t *testing.T) {
	for _, v := range []string{"", "a/b", "a\\b", "..", "-box", "box-", "BOX", "a.b", strings.Repeat("a", 64), "@region-", "@region-" + strings.Repeat("a", 33)} {
		if _, err := Key(v); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
	for _, v := range []string{"box", "g-123", "@region-ie"} {
		if _, err := Key(v); err != nil {
			t.Fatal(err)
		}
	}

}
