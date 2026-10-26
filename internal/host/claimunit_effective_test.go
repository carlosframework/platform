package host

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/rootstate"
)

func TestPlan14EffectiveBoundUnit(t *testing.T) {
	_, _, shape := plan14UnitBindingFixture(t, "console.service", "", "")
	shape.Program = strings.Repeat("a", 64)
	definition, err := claimBoundUnitDefinition(shape)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"FragmentPath": "/etc/systemd/system/console.service", "DropInPaths": "", "NeedDaemonReload": "no", "ExecStart": "{ path=/usr/bin/false ; argv[]=/usr/bin/false ; }", "IPAddressAllow": "", "IPAddressDeny": "", "Slice": instancectl.SliceName(shape.Host)}
	for _, line := range strings.Split(string(definition), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if k == "ExecStart" {
			continue
		}
		values[k] = v
	}
	for _, attack := range []string{"none", "DropInPaths", "User", "Group", "NoNewPrivileges", "ProtectSystem", "PrivatePIDs", "IPAddressAllow", "ExecStart", "NeedDaemonReload", "FragmentPath", "SocketBindAllow", "SocketBindDeny", "BindsTo", "PartOf"} {
		t.Run(attack, func(t *testing.T) {
			ctl := func(_ context.Context, args ...string) (string, error) {
				var out strings.Builder
				for _, key := range strings.Split(args[2], ",") {
					value := values[key]
					if key == attack {
						value = "forged"
						if key == "BindsTo" || key == "PartOf" {
							value = "carlos-edge.service"
						}
					}
					out.WriteString(key + "=" + value + "\n")
				}
				return out.String(), nil
			}
			err := claimEffectiveUnit(t.Context(), shape, ctl)
			if attack == "none" && err != nil {
				t.Fatal(err)
			}
			if attack != "none" && err == nil {
				t.Fatal("effective override accepted", attack)
			}
		})
	}
}

func TestPlan14EffectiveNetworkReduction(t *testing.T) {
	a, err := claimIPSet("localhost 169.254.0.0/16 169.254.169.254/32 fc00::/7 fd00:ec2::254/128")
	if err != nil {
		t.Fatal(err)
	}
	b, err := claimIPSet("127.0.0.0/8 ::1/128 169.254.0.0/16 fc00::/7")
	if err != nil || !slices.Equal(a, b) {
		t.Fatal(a, b, err)
	}
	c, err := claimIPSet("127.0.0.0/8 ::1/128 169.254.0.0/15 fc00::/7")
	if err != nil || slices.Equal(a, c) {
		t.Fatal("broadened set accepted", a, c, err)
	}
}

// egressNudgeBody is the drop-in systemd writes for root's egress nudge
// (`systemctl set-property --runtime <unit> IPAddressAllow=`, instancectl's
// nudgeRunning): its header comment, the unit's section and the empty
// reset.
const egressNudgeBody = "# This is a drop-in unit file extension, created via \"systemctl set-property\"\n# or an equivalent operation. Do not edit.\n[Service]\nIPAddressAllow=\n"

// egressNudgeCases are the drop-in sets the claim checks are given for a
// unit: only the nudge's drop-in, exact, is accepted (Task 14 review
// finding 1).
func egressNudgeCases(unit string) []struct {
	name, dropins, body string
	ok                  bool
} {
	nudge := claimNudgeDropinPath(unit)
	other := "/run/systemd/system.control/" + unit + ".d/50-IPAddressDeny.conf"
	return []struct {
		name, dropins, body string
		ok                  bool
	}{
		{"the nudge's drop-in alone", nudge, egressNudgeBody, true},
		{"the nudge's drop-in, no comment", nudge, "[Service]\nIPAddressAllow=\n", true},
		{"the nudge's name carrying an allow", nudge, "[Service]\nIPAddressAllow=\nIPAddressAllow=10.0.0.0/8\n", false},
		{"the nudge's name carrying another setting", nudge, "[Service]\nIPAddressAllow=\nIPAddressDeny=\n", false},
		{"the nudge's name in another section", nudge, "[Unit]\nIPAddressAllow=\n", false},
		{"the nudge's name, empty", nudge, "", false},
		{"the nudge's content under another name", other, egressNudgeBody, false},
		{"the nudge's drop-in and another", nudge + " " + other, egressNudgeBody, false},
		{"the nudge's drop-in twice", nudge + " " + nudge, egressNudgeBody, false},
	}
}

// withNudgeDropin swaps readClaimNudgeDropin (a package variable, so the
// test is not parallel) for one that answers body for the nudge's path
// and fails any other.
func withNudgeDropin(t *testing.T, unit, body string) {
	t.Helper()
	old := readClaimNudgeDropin
	t.Cleanup(func() { readClaimNudgeDropin = old })
	readClaimNudgeDropin = func(path string) ([]byte, error) {
		if path != claimNudgeDropinPath(unit) {
			t.Errorf("read %s, not the nudge's drop-in", path)
			return nil, os.ErrPermission
		}
		return []byte(body), nil
	}
}

func TestClaimEffectiveUnitAcceptsOnlyTheEgressNudgeDropin(t *testing.T) {
	_, _, shape := plan14UnitBindingFixture(t, "console.service", "", "")
	shape.Program = strings.Repeat("a", 64)
	definition, err := claimBoundUnitDefinition(shape)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"FragmentPath": "/etc/systemd/system/console.service", "DropInPaths": "", "NeedDaemonReload": "no", "ExecStart": "{ path=/usr/bin/false ; argv[]=/usr/bin/false ; }", "IPAddressAllow": "", "IPAddressDeny": "", "Slice": instancectl.SliceName(shape.Host)}
	for _, line := range strings.Split(string(definition), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && k != "ExecStart" {
			values[k] = v
		}
	}
	for _, tc := range egressNudgeCases(shape.Unit) {
		t.Run(tc.name, func(t *testing.T) {
			withNudgeDropin(t, shape.Unit, tc.body)
			ctl := func(_ context.Context, args ...string) (string, error) {
				var out strings.Builder
				for _, key := range strings.Split(args[2], ",") {
					value := values[key]
					if key == "DropInPaths" {
						value = tc.dropins
					}
					out.WriteString(key + "=" + value + "\n")
				}
				return out.String(), nil
			}
			err := claimEffectiveUnit(t.Context(), shape, ctl)
			if tc.ok && err != nil {
				t.Fatal("the nudge's drop-in refused:", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted", tc.dropins, tc.body)
			}
		})
	}
}

func TestClaimPredecessorAcceptsOnlyTheEgressNudgeDropin(t *testing.T) {
	b, in, _ := plan14UnitBindingFixture(t, "console.service", "", "")
	binding, err := b.establish(t.Context(), in.Host)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range egressNudgeCases(binding.Shape.Unit) {
		t.Run(tc.name, func(t *testing.T) {
			withNudgeDropin(t, binding.Shape.Unit, tc.body)
			k := claimPredecessorKernel{group: func(string) (rootstate.FileIdentity, bool, error) {
				return rootstate.FileIdentity{Device: 1, Inode: 2}, true, nil
			}}
			k.ctl = func(context.Context, ...string) (string, error) {
				return "ActiveState=active\nInvocationID=original\nControlGroup=/system.slice/console.service\nFragmentPath=/etc/systemd/system/console.service\nDropInPaths=" + tc.dropins, nil
			}
			_, err := k.capture(t.Context(), binding)
			if tc.ok && err != nil {
				t.Fatal("the nudge's drop-in refused:", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted", tc.dropins, tc.body)
			}
		})
	}
}
