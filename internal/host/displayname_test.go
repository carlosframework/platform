package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/status"
)

func TestResolveNameRegion(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
		logs int
	}{
		{map[string]string{}, "", 0},
		{map[string]string{"STATUS_NAME_REGION": "ie"}, "ie", 0},
		{map[string]string{"STATUS_NAME_REGION": "ie "}, "ie", 0},
		{map[string]string{"STATUS_NAME_REGION": "ie\n"}, "ie", 0},
		{map[string]string{"STATUS_NAME_REGION": "IE"}, "", 1},
		{map[string]string{"STATUS_NAME_REGION": "Ireland"}, "", 1},
		{map[string]string{"STATUS_NAME_REGION": "u-k"}, "", 1},
		{map[string]string{"STATUS_NAME_REGION": "ie", "CARLOS_FLEET": "acme"}, "", 0},
		{map[string]string{"STATUS_NAME_REGION": "ie", "CARLOS_FLEET": "bad name!"}, "", 0},
	} {
		var lines []string
		logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		got := resolveNameRegion(groupEnv(c.env), logf)
		if got != c.want || len(lines) != c.logs {
			t.Errorf("env %q: %q with %d log lines %q, want %q with %d", c.env, got, len(lines), lines, c.want, c.logs)
		}
	}
}

// readBox reads one published report back raw, so a test can see whether
// the name key is there at all, not just whether it decodes empty.
func readBox(t *testing.T, get func(string) ([]byte, error), label string) (status.Box, map[string]json.RawMessage) {
	t.Helper()
	body, err := get("status/boxes/" + label + ".json")
	if err != nil {
		t.Fatalf("report for %s: %v", label, err)
	}
	var b status.Box
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	return b, raw
}

func TestStatusTickStampsTheName(t *testing.T) {
	ctx := context.Background()
	reg, s, _ := statusFixture(t)
	label := status.Label("test-machine")
	if err := statusTick(ctx, s, reg, status.Probes{MachineID: "test-machine", NameRegion: "ie"}, true, ""); err != nil {
		t.Fatal(err)
	}
	get := func(k string) ([]byte, error) { b, _, err := s.Get(ctx, k); return b, err }
	want := status.DisplayName(label, "ie")
	if b, _ := readBox(t, get, label); want == "" || b.Name != want {
		t.Fatalf("report name %q, want %q", b.Name, want)
	}
	body, err := get("status/fleet.json")
	if err != nil {
		t.Fatal(err)
	}
	var f status.Fleet
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range f.Boxes {
		if b.Label == label {
			found = b.Name == want
		}
	}
	if !found {
		t.Fatalf("fleet.json lacks %s named %s: %s", label, want, body)
	}
}

func TestStatusTickNoNameRegionIsUnchanged(t *testing.T) {
	ctx := context.Background()
	reg, s, _ := statusFixture(t)
	if err := statusTick(ctx, s, reg, status.Probes{MachineID: "test-machine"}, false, ""); err != nil {
		t.Fatal(err)
	}
	get := func(k string) ([]byte, error) { b, _, err := s.Get(ctx, k); return b, err }
	if _, raw := readBox(t, get, status.Label("test-machine")); raw["name"] != nil {
		t.Fatalf("an unset STATUS_NAME_REGION published a name: %s", raw["name"])
	}
}

// A group box's name follows its g- reference, the label it publishes
// under, never the hashed pseudonym; and with no reference it publishes
// nothing at all, name or not (Review Focus 1).
func TestGroupBoxNameFollowsItsReference(t *testing.T) {
	ctx := context.Background()
	env := groupEnv(map[string]string{hostenv.BoxReference: hostenv.GroupReference})
	probes := status.Probes{MachineID: "m", NameRegion: "uk"}

	reg, s, victim := statusFixture(t)
	withGroupIdentity(t, "", "", errors.New("IMDS answered 500"))
	if err := groupStatusTick(ctx, s, reg, probes, false, "", env); !errors.Is(err, errNoGroupReference) {
		t.Fatalf("unresolved reference: %v", err)
	}
	if keys, _ := s.List(ctx, "status/boxes/"); len(keys) != 1 {
		t.Fatalf("published with no reference: %v", keys)
	}
	if got, _, _ := s.Get(ctx, "status/boxes/"+status.Label("machine-1")+".json"); string(got) != string(victim) {
		t.Fatalf("the victim's report was replaced: %s", got)
	}

	reg, s, _ = statusFixture(t)
	withGroupIdentity(t, "123456789012", "i-0a61f580df1acfa65", nil)
	if err := groupStatusTick(ctx, s, reg, probes, false, "", env); err != nil {
		t.Fatal(err)
	}
	ref := hostactors.GroupBoxReference("123456789012", "i-0a61f580df1acfa65")
	get := func(k string) ([]byte, error) { b, _, err := s.Get(ctx, k); return b, err }
	b, _ := readBox(t, get, ref)
	if want := status.DisplayName(ref, "uk"); b.Name != want || want == "" {
		t.Fatalf("group box name %q, want %q", b.Name, want)
	}
	if b.Name == status.DisplayName(status.Label("m"), "uk") {
		t.Fatalf("group box name %q came from the hashed pseudonym", b.Name)
	}
}
