package instancectl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancefs"
)

func (p *demoSnapshotSupervisor) mountName(id string) string {
	var b strings.Builder
	for _, c := range []byte(strings.TrimPrefix(filepath.Join(p.root, id, "work"), "/")) {
		switch {
		case c == '/':
			b.WriteByte('-')
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "\\x%02x", c)
		}
	}
	return b.String() + ".mount"
}
func (p *demoSnapshotSupervisor) prepareDisk(ctx context.Context, id string) error {
	if p.root != demoSnapshotRoot || p.s.DropInDir != "/run/systemd/system" || p.s.Run == nil {
		return democlaim.ErrSnapshot
	}
	dir := filepath.Join(p.root, id)
	root, err := instancefs.OpenRootBeneath(dir, ".")
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.Mkdir("work", 0700); err != nil {
		return err
	}
	image, err := instancefs.OpenBeneath(dir, "snapshot.img", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	// Allocate real blocks before reading input. nodiscard below preserves that
	// reservation. The loop filesystem bounds *all* worker files, not just DB/WAL.
	err = allocateSnapshotDisk(image)
	closeErr := image.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if _, err = p.s.Run(ctx, "/usr/sbin/mkfs.ext4", "-q", "-F", "-m", "0", "-O", "^has_journal", "-E", "nodiscard,lazy_itable_init=0", filepath.Join(dir, "snapshot.img")); err != nil {
		return err
	}
	content := fmt.Sprintf("[Unit]\nBindsTo=carlos-instance-control.service\nAfter=carlos-instance-control.service\n[Mount]\nWhat=%s/snapshot.img\nWhere=%s/work\nType=ext4\nOptions=loop,nosuid,nodev,noexec\nTimeoutSec=5\n", dir, dir)
	f, err := instancefs.OpenBeneath(p.s.DropInDir, p.mountName(id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	syncErr := f.Sync()
	closeErr = f.Close()
	if err != nil {
		return err
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	if _, err = p.s.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if _, err = p.s.Systemctl(ctx, "start", p.mountName(id)); err != nil {
		return err
	}
	if err = verifySnapshotDisk(filepath.Join(dir, "work")); err != nil {
		return err
	}
	work, err := instancefs.OpenRootBeneath(dir, "work")
	if err != nil {
		return err
	}
	defer work.Close()
	// systemd mounts this directory at /work before dropping to its dynamic UID.
	return work.Chmod(".", 0777)
}
func (p *demoSnapshotSupervisor) unmountDisk(ctx context.Context, id string) error {
	if p.s.DropInDir == "" {
		return democlaim.ErrSnapshot
	}
	unit := p.mountName(id)
	raw, err := p.s.Systemctl(ctx, "show", unit, "-p", "LoadState,ActiveState")
	if err != nil {
		return err
	}
	if snapshotProperties(raw)["LoadState"] != "not-found" {
		if _, err = p.s.Systemctl(ctx, "stop", unit); err != nil {
			return err
		}
	}
	if err = snapshotDiskUnmounted(filepath.Join(p.root, id, "work")); err != nil {
		return err
	}
	root, err := instancefs.OpenRootBeneath(p.s.DropInDir, ".")
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.Remove(unit); err != nil && !os.IsNotExist(err) {
		return err
	}
	_, err = p.s.Systemctl(ctx, "daemon-reload")
	return err
}

func (p *demoSnapshotSupervisor) checkUnit(ctx context.Context, id string) error {
	want := map[string]string{
		"Type": "exec", "RemainAfterExit": "yes", "DynamicUser": "yes", "Restart": "no",
		"MemoryMax": "268435456", "MemorySwapMax": "0", "TasksMax": "32", "CPUQuotaPerSecUSec": "500ms",
		"RuntimeMaxUSec": "2min", "TimeoutStopUSec": "5s", "KillMode": "control-group", "SendSIGKILL": "yes", "OOMPolicy": "kill",
		"LimitFSIZE": "268435456", "LimitFSIZESoft": "268435456", "WorkingDirectory": "/work",
		"ProtectSystem": "strict", "ProtectHome": "yes", "PrivateNetwork": "yes", "PrivateDevices": "yes", "PrivateIPC": "yes", "PrivatePIDs": "yes",
		"RestrictAddressFamilies": "AF_UNIX", "CapabilityBoundingSet": "", "AmbientCapabilities": "", "NoNewPrivileges": "yes",
		"RestrictNamespaces": "yes", "ProtectControlGroups": "yes", "ProtectProc": "invisible", "ProcSubset": "pid",
		"MemoryDenyWriteExecute": "yes", "NetworkNamespacePath": "", "JoinsNamespaceOf": "", "IPAddressAllow": "",
		"ProtectKernelTunables": "yes", "ProtectKernelModules": "yes", "ProtectKernelLogs": "yes", "ProtectClock": "yes", "ProtectHostname": "yes",
		"RemoveIPC": "yes", "LockPersonality": "yes", "RestrictRealtime": "yes", "Slice": "system.slice",
		"StandardInput": "null", "StandardOutput": "null", "StandardError": "null", "PassEnvironment": "",
	}
	keys := []string{"BindPaths", "BindReadOnlyPaths", "TemporaryFileSystem", "Environment", "EnvironmentFiles", "ExecStart", "IPAddressDeny", "RootDirectory", "RootImage", "ReadWritePaths"}
	for k := range want {
		keys = append(keys, k)
	}
	raw, err := p.s.Systemctl(ctx, "show", snapshotUnit(id), "-p", strings.Join(keys, ","))
	if err != nil {
		return err
	}
	actual := snapshotProperties(raw)
	for k, v := range want {
		if got, ok := actual[k]; !ok || got != v {
			return democlaim.ErrSnapshot
		}
	}
	binds := func(raw, want string) bool {
		return strings.TrimSuffix(strings.TrimSuffix(raw, ":rbind"), ":norbind") == want
	}
	if !binds(actual["BindPaths"], filepath.Join(p.root, id, "work")+":/work") || !binds(actual["BindReadOnlyPaths"], "/opt/carlos/carlos:/snapshot-worker") {
		return democlaim.ErrSnapshot
	}
	if actual["RootDirectory"] != "" || actual["RootImage"] != "" || actual["ReadWritePaths"] != "" || actual["EnvironmentFiles"] != "" {
		return democlaim.ErrSnapshot
	}
	if strings.Join(strings.Fields(actual["Environment"]), " ") != "HOME=/work TMPDIR=/work GOMEMLIMIT=192MiB" {
		return democlaim.ErrSnapshot
	}
	expected := strings.Fields("/data:ro /run:ro /var:ro /opt:ro /etc:ro /tmp:ro /dev/shm:ro /dev/mqueue:ro /dev/pts:ro")
	fields := strings.Fields(actual["TemporaryFileSystem"])
	if len(fields) != len(expected) {
		return democlaim.ErrSnapshot
	}
	for _, f := range expected {
		found := false
		for _, v := range fields {
			if f == v {
				found = true
			}
		}
		if !found {
			return democlaim.ErrSnapshot
		}
	}
	deny := actual["IPAddressDeny"]
	if deny != "any" && deny != "0.0.0.0/0 ::/0" && deny != "::/0 0.0.0.0/0" {
		return democlaim.ErrSnapshot
	}
	// systemctl formats ExecStart as a property record, including status fields.
	exec := actual["ExecStart"]
	if !strings.HasPrefix(exec, "{ path=/snapshot-worker ; argv[]=/snapshot-worker __demo-snapshot ; ignore_errors=no ; ") || strings.Count(exec, "path=") != 1 {
		return democlaim.ErrSnapshot
	}
	return nil
}
