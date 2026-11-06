package instancectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/democlaim"
)

func TestDemoSnapshotCheckUnitSystemd257(t *testing.T) {
	fixture, err := os.ReadFile("testdata/systemd257-snapshot-unit.txt")
	if err != nil {
		t.Fatal(err)
	}
	properties := string(fixture)
	id := strings.Repeat("A", 43)
	for _, tc := range []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "omittedEnvironmentFiles", raw: properties},
		{name: "emptyEnvironmentFiles", raw: properties + "EnvironmentFiles=\n"},
		{name: "environmentFiles", raw: properties + "EnvironmentFiles=/work/env (ignore_errors=no)\n", wantErr: true},
		{name: "memoryMax", raw: strings.Replace(properties, "MemoryMax=268435456\n", "MemoryMax=infinity\n", 1), wantErr: true},
		{name: "execStartPath", raw: strings.Replace(properties, "path=/snapshot-worker ;", "path=/work/worker ;", 1), wantErr: true},
		{name: "bindPaths", raw: strings.Replace(properties, "BindPaths="+filepath.Join(demoSnapshotRoot, id, "work"), "BindPaths=/work/other", 1), wantErr: true},
		{name: "missingNonEmptyProperty", raw: strings.Replace(properties, "PrivatePIDs=yes\n", "", 1), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantErr && tc.raw == properties {
				t.Fatal("fault did not change the fixture")
			}
			s := &Server{Systemctl: func(_ context.Context, args ...string) (string, error) {
				if len(args) != 4 || args[0] != "show" || args[1] != snapshotUnit(id) || args[2] != "-p" {
					t.Fatalf("unexpected systemctl arguments: %q", args)
				}
				if !slices.Contains(strings.Split(args[3], ","), "EnvironmentFiles") {
					t.Fatal("EnvironmentFiles must still be requested")
				}
				return tc.raw, nil
			}}
			p := &demoSnapshotSupervisor{s: s, root: demoSnapshotRoot}
			err := p.checkUnit(t.Context(), id)
			if tc.wantErr {
				if !errors.Is(err, democlaim.ErrSnapshot) {
					t.Fatalf("checkUnit = %v, want ErrSnapshot", err)
				}
			} else if err != nil {
				t.Fatalf("checkUnit = %v, want nil", err)
			}
		})
	}
}

func TestDemoClaimSnapshotEffectiveUnit(t *testing.T) {
	const properties = `Type=exec
RemainAfterExit=yes
DynamicUser=yes
Restart=no
MemoryMax=268435456
MemorySwapMax=0
TasksMax=32
CPUQuotaPerSecUSec=500ms
RuntimeMaxUSec=2min
TimeoutStopUSec=5s
KillMode=control-group
SendSIGKILL=yes
OOMPolicy=kill
LimitFSIZE=268435456
LimitFSIZESoft=268435456
WorkingDirectory=/work
ProtectSystem=strict
ProtectHome=yes
PrivateNetwork=yes
PrivateDevices=yes
PrivateIPC=yes
PrivatePIDs=yes
RestrictAddressFamilies=AF_UNIX
CapabilityBoundingSet=
AmbientCapabilities=
NoNewPrivileges=yes
RestrictNamespaces=yes
ProtectControlGroups=yes
ProtectProc=invisible
ProcSubset=pid
MemoryDenyWriteExecute=yes
NetworkNamespacePath=
JoinsNamespaceOf=
IPAddressAllow=
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
ProtectHostname=yes
RemoveIPC=yes
LockPersonality=yes
RestrictRealtime=yes
Slice=system.slice
StandardInput=null
StandardOutput=null
StandardError=null
PassEnvironment=
EnvironmentFiles=
RootDirectory=
RootImage=
ReadWritePaths=
TemporaryFileSystem=/data:ro /run:ro /var:ro /opt:ro /etc:ro /tmp:ro /dev/shm:ro /dev/mqueue:ro /dev/pts:ro
Environment=HOME=/work TMPDIR=/work GOMEMLIMIT=192MiB
IPAddressDeny=0.0.0.0/0 ::/0
ExecStart={ path=/snapshot-worker ; argv[]=/snapshot-worker __demo-snapshot ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }
BindReadOnlyPaths=/opt/carlos/carlos:/snapshot-worker:rbind
`
	for _, fault := range []string{"none", "memory", "swap", "tasks", "runtime", "killMode", "slice", "network", "credentials", "siblingBind", "writableOutsideQuota", "extraEnvironment", "rootImage", "executable", "missingProperty"} {
		t.Run(fault, func(t *testing.T) {
			f := newSnapshotFixture(t)
			raw := properties + "BindPaths=" + filepath.Join(f.p.root, f.op, "work") + ":/work:rbind\n"
			switch fault {
			case "memory":
				raw = strings.ReplaceAll(raw, "MemoryMax=268435456", "MemoryMax=infinity")
			case "swap":
				raw = strings.ReplaceAll(raw, "MemorySwapMax=0", "MemorySwapMax=infinity")
			case "tasks":
				raw = strings.ReplaceAll(raw, "TasksMax=32", "TasksMax=infinity")
			case "runtime":
				raw = strings.ReplaceAll(raw, "RuntimeMaxUSec=2min", "RuntimeMaxUSec=infinity")
			case "killMode":
				raw = strings.ReplaceAll(raw, "KillMode=control-group", "KillMode=process")
			case "slice":
				raw = strings.ReplaceAll(raw, "Slice=system.slice", "Slice=other.slice")
			case "network":
				raw = strings.ReplaceAll(raw, "PrivateNetwork=yes", "PrivateNetwork=no")
			case "credentials":
				raw = strings.ReplaceAll(raw, "/etc:ro ", "")
			case "siblingBind":
				raw = strings.ReplaceAll(raw, ":/work:rbind", ":/work:rbind /data/sibling:/sibling:rbind")
			case "writableOutsideQuota":
				raw = strings.ReplaceAll(raw, "ReadWritePaths=\n", "ReadWritePaths=/var\n")
			case "extraEnvironment":
				raw = strings.ReplaceAll(raw, "GOMEMLIMIT=192MiB", "GOMEMLIMIT=192MiB LD_PRELOAD=/work/preload")
			case "rootImage":
				raw = strings.ReplaceAll(raw, "RootImage=\n", "RootImage=/work/image\n")
			case "executable":
				raw = strings.ReplaceAll(raw, "__demo-snapshot ;", "__demo-snapshot /data/credentials ;")
			case "missingProperty":
				raw = strings.ReplaceAll(raw, "PrivatePIDs=yes\n", "")
			}
			f.s.Systemctl = func(context.Context, ...string) (string, error) { return raw, nil }
			err := f.p.checkUnit(t.Context(), f.op)
			if (err == nil) != (fault == "none") {
				t.Fatal("effective restrictions verdict", err)
			}
		})
	}
}
