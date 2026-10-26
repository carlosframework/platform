package host

import (
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
)

// systemdNudgeDropInPaths is DropInPaths as systemd printed it for a
// nudged unit of a host with a dash, verbatim (root-runner run
// 20261025T184830-a90f6c: `systemctl show -p DropInPaths --value`).
const systemdNudgeDropInPaths = `"/run/systemd/system.control/carlos-instance@shop\\x2da.example.service.d/50-IPAddressAllow.conf"`

func TestSystemdShowList(t *testing.T) {
	t.Parallel()
	nudge := `/run/systemd/system.control/carlos-instance@shop\x2da.example.service.d/50-IPAddressAllow.conf`
	for _, tc := range []struct {
		name, in string
		want     []string
		err      bool
	}{
		{name: "empty", in: ""},
		{name: "systemd's quoted escaped unit", in: systemdNudgeDropInPaths, want: []string{nudge}},
		{name: "plain paths", in: "/etc/systemd/system/a.service.d/x.conf /run/systemd/system/a.service.d/y.conf",
			want: []string{"/etc/systemd/system/a.service.d/x.conf", "/run/systemd/system/a.service.d/y.conf"}},
		{name: "plain then quoted", in: "/run/systemd/system/u.d/60-claim-launch.conf " + systemdNudgeDropInPaths,
			want: []string{"/run/systemd/system/u.d/60-claim-launch.conf", nudge}},
		{name: "quoted then plain", in: systemdNudgeDropInPaths + " /x", want: []string{nudge, "/x"}},
		{name: "every escape shell_maybe_quote writes, and a space", in: `"/a b\"c\\d\` + "`" + `e\$f"`, want: []string{"/a b\"c\\d`e$f"}},
		{name: "unterminated quote", in: `"/a`, err: true},
		{name: "a backslash before another byte", in: `"/a\x2d"`, err: true},
		{name: "a trailing backslash", in: `"/a\`, err: true},
		{name: "a backslash outside quotes", in: `/a\x2d`, err: true},
		{name: "a quote inside a plain string", in: `/a"b"`, err: true},
		{name: "two strings run together", in: `"/a""/b"`, err: true},
		{name: "two spaces", in: "/a  /b", err: true},
		{name: "a trailing space", in: "/a ", err: true},
		{name: "a leading space", in: " /a", err: true},
		{name: "a control byte outside quotes", in: "/a\t/b", err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := systemdShowList(tc.in)
			if (err != nil) != tc.err || !slices.Equal(got, tc.want) {
				t.Fatalf("systemdShowList(%q) = %q, %v; want %q, error %v", tc.in, got, err, tc.want, tc.err)
			}
		})
	}
}

// TestClaimDropinsBesidesNudgeQuotedByShow: the claim checks take
// DropInPaths as systemd prints it for a nudged unit of a host with a
// dash, quoted, and accept the nudge (Task 15 root-runner run
// 20261025T184830-a90f6c; before, the quoted path was an unknown drop-in
// and the claim start was refused). Not parallel: withNudgeDropin swaps
// readClaimNudgeDropin.
func TestClaimDropinsBesidesNudgeQuotedByShow(t *testing.T) {
	unit := instancectl.UnitName(instancectl.RoleRun, "shop-a.example")
	if claimNudgeDropinPath(unit) != `/run/systemd/system.control/carlos-instance@shop\x2da.example.service.d/50-IPAddressAllow.conf` {
		t.Fatalf("fixture: the nudge path is %s", claimNudgeDropinPath(unit))
	}
	withNudgeDropin(t, unit, egressNudgeBody)
	rest, err := claimDropinsBesidesNudge(unit, systemdNudgeDropInPaths)
	if err != nil || len(rest) != 0 {
		t.Fatalf("claimDropinsBesidesNudge(systemd's DropInPaths) = %q, %v; want the nudge accepted", rest, err)
	}
	// Another drop-in, quoted the same way, is still returned to refuse.
	other := `"/run/systemd/system/carlos-instance@shop\\x2da.example.service.d/60-claim-launch.conf"`
	rest, err = claimDropinsBesidesNudge(unit, systemdNudgeDropInPaths+" "+other)
	if err != nil || !slices.Equal(rest, []string{`/run/systemd/system/carlos-instance@shop\x2da.example.service.d/60-claim-launch.conf`}) {
		t.Fatalf("with another drop-in: %q, %v", rest, err)
	}
	// A list systemd would not print is refused.
	if _, err := claimDropinsBesidesNudge(unit, `"/run/unterminated`); err == nil {
		t.Fatal("a malformed DropInPaths was not refused")
	}
}
