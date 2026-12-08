package execsandbox

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGVisorHardening(t *testing.T) {
	want := map[string]string{
		"ProtectSystem": "strict", "ProtectHome": "yes", "PrivateTmp": "yes",
		"ProtectKernelTunables": "yes", "ProtectKernelModules": "yes", "ProtectKernelLogs": "yes",
		"ProtectClock": "yes", "ProtectHostname": "yes", "ProtectControlGroups": "yes",
		// F4 round 2: strict, its own cgroup namespace; systemd 257 shows
		// the mode here and yes above.
		"ProtectControlGroupsEx": "strict",
		"LockPersonality":        "yes", "RestrictRealtime": "yes", "SystemCallArchitectures": "native",
		// gvisor follow-ups: the syscall deny-list, groups expanded as
		// systemd 257 shows them, answering ENOSYS (38).
		"SystemCallFilter":      "~_sysctl add_key adjtimex afs_syscall bdflush bpf break clock_adjtime clock_adjtime64 clock_settime clock_settime64 create_module delete_module finit_module ftime get_kernel_syms getpmsg gtty idle init_module io_uring_enter io_uring_register io_uring_setup ioperm iopl kexec_file_load kexec_load keyctl lock modify_ldt mpx open_by_handle_at pciconfig_iobase pciconfig_read pciconfig_write perf_event_open prof profil putpmsg query_module reboot request_key s390_pci_mmio_read s390_pci_mmio_write security setns settimeofday sgetmask ssetmask stime stty subpage_prot swapoff swapon sys_debug_setcontext sysfs tuxcall ulimit uselib userfaultfd ustat vm86 vm86old vserver",
		"SystemCallErrorNumber": "38",
		// F4: the measured host bounding set, as systemctl shows it.
		"CapabilityBoundingSet": "cap_chown cap_dac_override cap_setgid cap_setuid cap_sys_admin cap_setfcap",
		"IPAddressDeny":         "0.0.0.0/0 ::/0",
		"InaccessiblePaths":     "/etc/carlos -/etc/carlos-mailer -/etc/carlos-inference -/etc/shadow -/etc/gshadow -/etc/ssh",
		// F4 round 2: whole trees emptied (every app's build, every
		// tenant's data, every socket and runsc state on the box, /var);
		// each unit binds back what it is handed.
		"TemporaryFileSystem": "/data:ro /opt:ro /run:ro /var:ro",
	}
	got := GVisorHardening()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hardening=%v, want %v", got, want)
	}
	got["ProtectSystem"] = "no"
	delete(got, "ProtectHome")
	got["Unmeasured"] = "yes"
	if !reflect.DeepEqual(GVisorHardening(), want) {
		t.Fatal("caller mutation changed the pinned contract")
	}
	const lines = "ProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectClock=yes\nProtectHostname=yes\nProtectControlGroups=strict\nLockPersonality=yes\nRestrictRealtime=yes\nSystemCallArchitectures=native\n" +
		"SystemCallFilter=~@module @reboot @swap @raw-io @clock @cpu-emulation @obsolete @keyring bpf perf_event_open userfaultfd io_uring_setup io_uring_enter io_uring_register open_by_handle_at setns\n" +
		"SystemCallErrorNumber=ENOSYS\n" +
		"CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_SETGID CAP_SETUID CAP_SYS_ADMIN CAP_SETFCAP\n" +
		"IPAddressDeny=any\n" +
		"InaccessiblePaths=/etc/carlos -/etc/carlos-mailer -/etc/carlos-inference -/etc/shadow -/etc/gshadow -/etc/ssh\n" +
		"TemporaryFileSystem=/data:ro /opt:ro /run:ro /var:ro\n"
	for range 3 {
		if got := GVisorHardeningLines(); got != lines {
			t.Fatalf("hardening lines=%q, want %q", got, lines)
		}
	}
}

// F4: no capability that runsc and the hooks were never measured to need
// (or that only runsc setup checked and survived without) is in the set,
// and no_new_privs stays out because runsc cannot start its gofer under it.
func TestGVisorHostContainment(t *testing.T) {
	got := GVisorHardening()
	// Round 1 (root-runner 20261129T135744-f236f0): the five the gofer and
	// sentry keep are held in runsc's own user namespace, not bounded here.
	for _, absent := range []string{"cap_dac_read_search", "cap_fowner", "cap_fsetid", "cap_sys_chroot", "cap_sys_ptrace", "cap_kill", "cap_net_admin", "cap_net_raw", "cap_net_bind_service", "cap_sys_module", "cap_sys_rawio", "cap_sys_resource", "cap_setpcap", "cap_ipc_lock", "cap_mac_admin", "cap_mac_override", "cap_bpf", "cap_perfmon", "cap_mknod", "cap_audit_write", "cap_sys_boot", "cap_sys_time", "cap_syslog"} {
		for _, c := range strings.Fields(got["CapabilityBoundingSet"]) {
			if c == absent {
				t.Errorf("unmeasured capability %s pinned", absent)
			}
		}
	}
	if len(strings.Fields(got["CapabilityBoundingSet"])) != 6 {
		t.Errorf("bounding set %q", got["CapabilityBoundingSet"])
	}
	if !strings.HasPrefix(got["InaccessiblePaths"], "/etc/carlos ") {
		t.Error("/etc/carlos must be hidden and required")
	}
	if _, ok := got["NoNewPrivileges"]; ok {
		t.Error("NoNewPrivileges pinned, but runsc refuses it")
	}
	// The deny-list leaves runsc what it needs: ptrace (@debug) and the
	// mount calls (@mount), and the calls it makes its sandbox with.
	denied := strings.Fields(strings.TrimPrefix(got["SystemCallFilter"], "~"))
	if !strings.HasPrefix(got["SystemCallFilter"], "~") || len(denied) == 0 {
		t.Fatalf("SystemCallFilter=%q is not a deny-list", got["SystemCallFilter"])
	}
	for _, needed := range []string{"ptrace", "process_vm_readv", "mount", "umount2", "pivot_root", "chroot", "unshare", "clone", "clone3", "seccomp", "setuid", "setgid", "capset", "prctl", "openat2"} {
		if slices.Contains(denied, needed) {
			t.Errorf("runsc needs %s, which the deny-list refuses", needed)
		}
	}
	for _, refused := range []string{"bpf", "perf_event_open", "userfaultfd", "io_uring_setup", "io_uring_enter", "io_uring_register", "open_by_handle_at", "kexec_load", "kexec_file_load", "init_module", "finit_module", "reboot", "swapon", "keyctl", "clock_settime", "setns"} {
		if !slices.Contains(denied, refused) {
			t.Errorf("the deny-list lets %s through", refused)
		}
	}
	for _, name := range gvisorSyscallDenyRequired {
		if slices.Contains(gvisorSyscallRunscNeeds, name) {
			t.Errorf("%s is both required denied and needed by runsc", name)
		}
	}
	if !gvisorSyscallFilterShown(got["SystemCallFilter"]) {
		t.Error("the pinned expansion does not meet its own contract")
	}
	if got["SystemCallErrorNumber"] != "38" {
		t.Errorf("SystemCallErrorNumber=%q: a denied call must answer ENOSYS, not kill runsc", got["SystemCallErrorNumber"])
	}
}

// systemd keeps IP access lists in a hashed set, so the two families read
// back in either order from boot to boot (root-runner 20261129T120613-32b7d2
// refused a probe over it). The set is still exact.
func TestGVisorHardeningShown(t *testing.T) {
	for _, tc := range []struct {
		name, got string
		ok        bool
	}{
		{"IPAddressDeny", "0.0.0.0/0 ::/0", true},
		{"IPAddressDeny", "::/0 0.0.0.0/0", true},
		{"IPAddressDeny", "0.0.0.0/0", false},
		{"IPAddressDeny", "::/0", false},
		{"IPAddressDeny", "", false},
		{"IPAddressDeny", "0.0.0.0/0 ::/0 10.0.0.0/8", false},
		{"IPAddressDeny", "0.0.0.0/0 0.0.0.0/0", false},
		{"CapabilityBoundingSet", GVisorHardening()["CapabilityBoundingSet"], true},
		{"CapabilityBoundingSet", "cap_setfcap cap_chown cap_dac_override cap_setgid cap_setuid cap_sys_admin", false},
		// The syscall filter's contract (gvisor follow-ups round 1).
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"], true},
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"] + " a_future_obsolete_call", true},
		{"SystemCallFilter", strings.Replace(GVisorHardening()["SystemCallFilter"], " setns ", " ", 1), false},
		{"SystemCallFilter", strings.Replace(GVisorHardening()["SystemCallFilter"], " kexec_load ", " ", 1), false},
		{"SystemCallFilter", strings.TrimPrefix(GVisorHardening()["SystemCallFilter"], "~"), false},
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"] + " ptrace", false},
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"] + " mount", false},
		// Per-call actions, as systemd shows them (Astra R2 check).
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"] + " mount:EPERM", false},
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"] + " ptrace:EPERM", false},
		{"SystemCallFilter", GVisorHardening()["SystemCallFilter"] + " a_future_obsolete_call:EPERM", true},
		{"SystemCallFilter", strings.Replace(GVisorHardening()["SystemCallFilter"], " setns ", " setns:EPERM ", 1), false},
		{"SystemCallFilter", strings.Replace(GVisorHardening()["SystemCallFilter"], " bpf ", " bpf:ENOSYS ", 1), false},
		{"SystemCallFilter", "~", false},
		{"SystemCallFilter", "", false},
		{"SystemCallErrorNumber", "38", true},
		{"SystemCallErrorNumber", "1", false},
		{"SystemCallErrorNumber", "2147483646", false},
		{"ProtectSystem", "strict", true},
		{"ProtectSystem", "full", false},
		{"Unpinned", "", false},
	} {
		if got := GVisorHardeningShown(tc.name, tc.got); got != tc.ok {
			t.Errorf("%s=%q: shown %t, want %t", tc.name, tc.got, got, tc.ok)
		}
	}
}
