package instancectl

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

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
