package host

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

// Preserve the exact measurement input. The template comparison below requires
// the shipped units and pinned properties to match these tested bytes.
const gvisorCandidateHardening = `ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
ProtectHostname=yes
ProtectControlGroups=strict
LockPersonality=yes
RestrictRealtime=yes
SystemCallArchitectures=native
SystemCallFilter=~@module @reboot @swap @raw-io @clock @cpu-emulation @obsolete @keyring bpf perf_event_open userfaultfd io_uring_setup io_uring_enter io_uring_register open_by_handle_at setns
SystemCallErrorNumber=ENOSYS
CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_SETGID CAP_SETUID CAP_SYS_ADMIN CAP_SETFCAP
IPAddressDeny=any
InaccessiblePaths=/etc/carlos -/etc/carlos-mailer -/etc/carlos-inference -/etc/shadow -/etc/gshadow -/etc/ssh
TemporaryFileSystem=/data:ro /opt:ro /run:ro /var:ro
`

func TestGVisorMeasuredTemplates(t *testing.T) {
	checkGVisorMeasuredTemplates(t)
}

func checkGVisorMeasuredTemplates(t *testing.T) {
	t.Helper()
	if execsandbox.GVisorHardeningLines() != gvisorCandidateHardening {
		t.Fatal("pinned hardening differs from measured candidates")
	}
	for name, skeleton := range map[string]string{
		"carlos-instance-gvisor@.service":      gvisorRunSkeleton,
		"carlos-instance-gvisor-probe.service": gvisorProbeSkeleton,
		"carlos-demo-build-gvisor@.service":    gvisorBuildSkeleton,
	} {
		raw, err := unitsFS.ReadFile("units/" + name)
		if err != nil || string(raw) != skeleton+execsandbox.GVisorHardeningLines() {
			t.Errorf("%s differs from the measured skeleton and hardening: %v", name, err)
		}
	}
}

func gvisorProbeReport(raw []byte, nonce string) (instancectl.ProbeReport, error) {
	var report instancectl.ProbeReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return report, err
	}
	if nonce == "" || report.Nonce != nonce {
		return report, errors.New("probe nonce mismatch")
	}
	return report, nil
}

func TestGVisorProbeReportNonce(t *testing.T) {
	for _, tc := range []struct {
		raw, nonce string
		ok         bool
	}{
		{`{"nonce":"fresh","ready":false}`, "fresh", true},
		{`{"nonce":"stale"}`, "fresh", false},
		{`{}`, "fresh", false},
		{`{}`, "", false},
		{`{"nonce":"fresh"} {"nonce":"fresh"}`, "fresh", false},
		{`{"nonce":`, "fresh", false},
	} {
		if _, err := gvisorProbeReport([]byte(tc.raw), tc.nonce); (err == nil) != tc.ok {
			t.Errorf("report=%q nonce=%q: %v", tc.raw, tc.nonce, err)
		}
	}
}

const gvisorRunSkeleton = `[Unit]
Description=carlos gVisor demo instance %I
BindsTo=carlos-edge.service
# BindsTo= stops this unit with the edge, and carries a restart of the
# edge here as a stop and then a start. That start is skipped (#1981):
# the unit starts only when instance-control marked it, and the edge
# clears the marks as it starts (instancectl/startmarks.go). No marks
# directory, no check.
ConditionPathExists=|/run/carlos-control/started/%n
ConditionPathExists=|!/run/carlos-control/started
Requires=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount
After=carlos-edge.service data-instances.mount run-carlos-instances.mount run-carlos-logs.mount
Before=carlos-edge-drain.service
[Service]
Type=exec
User=root
Group=root
Slice=carlos-instances-%i.slice
ExecStart=
Restart=no
KillMode=mixed
# Let attached runsc wait for the guest after ExecStop sends TERM to guest init.
KillSignal=SIGCONT
TimeoutStopSec=20
SuccessExitStatus=129 130 141 143
# runsc and every hook write to the journal. Only ExecStart gets the
# log socket, through the drop-in's OpenFile=, for the guest's own output.
StandardOutput=journal
StandardError=journal
TasksMax=320
OOMScoreAdjust=500
OOMPolicy=kill
`

const gvisorProbeSkeleton = `[Unit]
Description=carlos gVisor instance probe
Requires=data-instances.mount run-carlos-instances.mount
After=data-instances.mount run-carlos-instances.mount
[Service]
Type=exec
User=root
Group=root
Slice=carlos-instances.slice
ExecStart=
Restart=no
KillMode=mixed
# Let attached runsc wait for the guest after ExecStop sends TERM to guest init.
KillSignal=SIGCONT
RuntimeMaxSec=30
TimeoutStopSec=20
StandardOutput=append:/run/carlos-control/gvisor-probe.out
StandardError=journal
MemoryMax=301989888
MemoryHigh=271790892
MemorySwapMax=301989888
TasksMax=320
CPUQuota=50%
CPUWeight=50
IOWeight=50
OOMPolicy=kill
`

const gvisorBuildSkeleton = `[Unit]
Description=carlos gVisor offline demo build
BindsTo=carlos-instance-control.service
After=carlos-instance-control.service
[Service]
Type=exec
RemainAfterExit=yes
User=root
Group=root
Slice=carlos-demo-builds.slice
ExecStart=
Restart=no
KillMode=control-group
RuntimeMaxSec=180
TimeoutStopSec=5
SendSIGKILL=yes
OOMPolicy=kill
MemoryMax=1107296256
MemoryHigh=996566625
MemorySwapMax=0
TasksMax=192
CPUQuota=50%
CPUWeight=10
UMask=0077
StandardInput=null
StandardOutput=null
StandardError=null
`
