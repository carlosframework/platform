package execsandbox

import (
	"slices"
	"strings"
)

// One host-unit property: the directive every gVisor template carries and
// the value `systemctl show` (systemd 257) reads back for it. The two
// differ for the capability set (names lowercased, in kernel order), the
// IP deny (any is shown as both whole families) and the cgroup
// protection (strict is shown as yes, with the mode in
// ProtectControlGroupsEx=). A property with no directive is read back
// only.
type hardeningProperty struct{ name, directive, shown string }

// The first twelve were measured with run, probe and compiler-shaped guests
// in root-runner 20261108T230205-7f89b9. These constrain the host runtime;
// guest caps stay zero. ProtectControlGroups= among them is strict since
// F4 round 2 (below).
//
// The rest are host-side containment (gVisor flagship plan slice 3,
// F4), so that a runsc or gofer escape no longer lands as root with every
// capability, the host network and the box's secrets. Measured with
// --directfs=true on the production units (run, probe, build and the stop
// hooks):
//
//   - CapabilityBoundingSet=: root-runner 20261129T112028-1dfef5 traced
//     every capability check the units' processes made (kprobe on
//     cap_capable). Round 1 then decided the set by leave-one-out through
//     the production probe, run (with its stop hooks and a guest file
//     operations fixture: chmod, chown and chgrp to itself, set-group-ID
//     directory inheritance, utimes and more) and build, each candidate
//     first reset (CapabilityBoundingSet= empty) and read back from the
//     unit and its runsc parent. Root-runner 20261129T135744-f236f0:
//     without DAC_READ_SEARCH, FOWNER, FSETID, SYS_CHROOT or SYS_PTRACE
//     everything still works, so none is pinned. The gofer and sentry
//     still hold those, and more, inside the user namespace runsc makes
//     for them, which starts with a full bounding set of its own; the
//     unit's set bounds only the box's namespace. Root-runner
//     20261129T140528-ae42c4 left each of the six below out in turn and
//     each broke a runtime phase: without CHOWN or DAC_OVERRIDE the
//     instance-exit hook writes no carlos-owned exit record; without
//     SETGID, SETUID, SYS_ADMIN or SETFCAP runsc never starts the probe
//     guest (the user namespace and its uid map need them). Round 2
//     repeated the leave-one-out under its covers and strict cgroups
//     (root-runner 20261129T152006-cf5bb7): the same six, each needed, and
//     no candidate's processes ran outside it.
//   - IPAddressDeny=any: with --network=none nothing in these units sends
//     IP traffic.
//   - InaccessiblePaths=: root's configuration and secrets, the mailer's,
//     the password hashes and the SSH host keys. Nothing in these units
//     reads them.
//   - TemporaryFileSystem=: the one filesystem contract (round 2;
//     GVisorView): /data, /opt, /run and /var emptied, the unit's own
//     paths bound back. From inside each unit, another app's build under
//     /opt/carlos, another tenant's files and socket, systemd's private
//     socket, D-Bus, the console's and the db-read sockets, the agent's
//     and root's control socket and other runsc state are all refused
//     (root-runner 20261129T152006-cf5bb7). /proc stays the box's: the
//     kernel already refuses /proc/<pid>/root of another unit's runsc
//     parent (below), and nothing here was measured without /proc/sys,
//     which ProcSubset=pid would hide.
//   - SystemCallFilter=: a deny-list, not an allow-list (gvisor
//     follow-ups, after Fable's S3 F4 R1 review): the kernel interfaces
//     nothing here uses, each a way past the bounding set's intent, plus
//     setns. Checked against every syscall the units made in the S3
//     root-runner runs (run, probe, build, the stop hooks, and the failed
//     starts' cleanup in the leave-one-out): of these only runsc's own
//     io_uring_setup probe ever ran, and it takes ENOSYS
//     (SystemCallErrorNumber=) as a kernel without io_uring. @debug
//     (ptrace) and @mount stay allowed: runsc needs both. setns closes
//     the CAP_SETUID route's second half: a child that switches to a
//     host user can open that user's /proc/<pid>/ns/cgroup, and the
//     parent, holding SYS_ADMIN, could join the box's cgroup namespace
//     and leave its unit's cgroup. Nothing in these units calls it
//     (runsc makes its namespaces with clone). The filter is installed
//     for every command of the unit, and inherited by every process
//     runsc starts; under systrap a guest's own calls are trapped by the
//     sentry's filter first, so the guest sees no change. There is no
//     SystemCallLog= beside it: a denied call's ERRNO outranks LOG, so
//     the kernel records none of them (a unit denying and logging bpf
//     and io_uring_setup left no audit record; logging bpf alone left
//     one, root-runner 20261129T212337-5aea10).
//   - ProtectControlGroups=strict: the unit runs in a cgroup namespace of
//     its own with /sys/fs/cgroup read-only. Round 2 measured it on all
//     three units (root-runner 20261129T152006-cf5bb7): runsc runs, and
//     a process with the parent's bounding set that mounts cgroup2 afresh
//     and writes itself into a cgroup outside the unit is refused: the
//     fresh mount shows only the unit's own subtree.
//
// What the covers claim (round 1, ruling 4). The InaccessiblePaths= and
// TemporaryFileSystem= covers bind a process that has dropped SYS_ADMIN:
// the gofer and the sentry once runsc has set them up. They do not bind
// the runsc parent (runsc run, the unit's main process for its whole
// life) or the hooks (runsc kill and delete, carlos instance-exit): those
// keep the whole bounding set, SYS_ADMIN included, so they can unmount a
// cover in a private mount namespace, or mount the box's disk, and read
// what it hid. Unmounting the /run cover shows only the disk's empty
// /run: systemd unmounted the box's /run in the unit before it mounted
// the cover, so the box's sockets do not come back that way. They cannot
// enter the host's mount namespace: opening and joining PID 1's needs
// SYS_PTRACE and SYS_CHROOT, which round 1 dropped. They cannot read
// another unit's view through /proc/<pid>/root of its runsc parent either:
// the kernel refuses it with or without SYS_ADMIN (round 2). The witness
// (TestRootGVisorContainment) checks each, with the unit's set and
// without SYS_ADMIN.
//
// One route stays open with or without SYS_ADMIN (gvisor follow-ups,
// witnessed): a child that switches, with SETUID and SETGID, to the user
// of a host process holding no capabilities opens its /proc/<pid>/root
// and hands it back. That is the box's own root, where / is read-write
// and the unit's ProtectSystem= does not reach: root reads the box's
// files through it and creates files on the box's disk (both witnessed
// in every unit, root-runner 20261129T212337-5aea10). No unit
// property closes it and keeps runsc working: ProtectProc= does not hide
// a process from its own user, and PrivatePIDs= gives each command its
// own PID namespace, so runsc kill and delete would look for the wrong
// process IDs. The same child's /proc/<pid>/ns/cgroup is refused at
// setns, which the deny-list denies.
//
// A process that did leave the unit's cgroup would lose the unit's IP
// filter (the instance metadata service and the box's IAM role would be
// reachable), its memory, CPU and task limits, and the stop proof, which
// reads the unit's cgroup. Strict cgroups refuse the one route witnessed;
// the six-capability set is what runsc needs, not a boundary against a
// compromised parent or hook. Against code running as one of them the
// boundary is the bounding set alone; holding against it needs mandatory
// access control or privileged setup moved out of the unit, not more
// mounts.
//
// NoNewPrivileges=yes is not set: under it runsc cannot start its gofer
// ("cannot create gofer process: gofer: fork/exec /proc/self/exe:
// operation not permitted", runsc debug log, run 20261129T114223-da8d8f).
var gvisorHardening = []hardeningProperty{
	{"ProtectSystem", "strict", "strict"},
	{"ProtectHome", "yes", "yes"},
	{"PrivateTmp", "yes", "yes"},
	{"ProtectKernelTunables", "yes", "yes"},
	{"ProtectKernelModules", "yes", "yes"},
	{"ProtectKernelLogs", "yes", "yes"},
	{"ProtectClock", "yes", "yes"},
	{"ProtectHostname", "yes", "yes"},
	{"ProtectControlGroups", "strict", "yes"},
	{"ProtectControlGroupsEx", "", "strict"},
	{"LockPersonality", "yes", "yes"},
	{"RestrictRealtime", "yes", "yes"},
	{"SystemCallArchitectures", "native", "native"},
	{"SystemCallFilter", gvisorSyscallDeny, gvisorSyscallDenyShown},
	{"SystemCallErrorNumber", "ENOSYS", "38"},
	{"CapabilityBoundingSet", strings.Join(gvisorCapabilities, " "), strings.ToLower(strings.Join(gvisorCapabilities, " "))},
	{"IPAddressDeny", "any", "0.0.0.0/0 ::/0"},
	{"InaccessiblePaths", gvisorHidden, gvisorHidden},
	{"TemporaryFileSystem", gvisorEmptied, gvisorEmptied},
}

// gvisorSyscallDeny is the units' syscall deny-list (the leading ~): the
// kernel module, reboot and kexec, swap, raw I/O, clock, CPU emulation,
// obsolete and keyring groups, eBPF, perf events, userfaultfd, io_uring,
// file handles and namespace joins. Not @debug or @mount.
// kexec_load and kexec_file_load are in @reboot, and the readback
// requires both by name.
const gvisorSyscallDeny = "~@module @reboot @swap @raw-io @clock @cpu-emulation @obsolete @keyring bpf perf_event_open userfaultfd io_uring_setup io_uring_enter io_uring_register open_by_handle_at setns"

// gvisorSyscallDenyShown is how systemd 257.13 with libseccomp 2.6.0
// shows gvisorSyscallDeny: the groups expanded, sorted, every name
// libseccomp knows whether or not this architecture has the call. The
// same on amd64 (docs-t1) and arm64 (root-runner 20261129T200358-ff77a7).
const gvisorSyscallDenyShown = "~_sysctl add_key adjtimex afs_syscall bdflush bpf break clock_adjtime clock_adjtime64 clock_settime clock_settime64 create_module delete_module finit_module ftime get_kernel_syms getpmsg gtty idle init_module io_uring_enter io_uring_register io_uring_setup ioperm iopl kexec_file_load kexec_load keyctl lock modify_ldt mpx open_by_handle_at pciconfig_iobase pciconfig_read pciconfig_write perf_event_open prof profil putpmsg query_module reboot request_key s390_pci_mmio_read s390_pci_mmio_write security setns settimeofday sgetmask ssetmask stime stty subpage_prot swapoff swapon sys_debug_setcontext sysfs tuxcall ulimit uselib userfaultfd ustat vm86 vm86old vserver"

// gvisorSyscallDenyRequired is what the readback requires the filter to
// deny: every name gvisorSyscallDenyShown lists (the groups as reviewed,
// expanded by systemd 257.13 and libseccomp 2.6.0), less
// sys_debug_setcontext, a powerpc name that libseccomp's table puts in
// the expansion though no group lists it.
var gvisorSyscallDenyRequired = func() []string {
	names := strings.Fields(strings.TrimPrefix(gvisorSyscallDenyShown, "~"))
	return slices.DeleteFunc(names, func(name string) bool { return name == "sys_debug_setcontext" })
}()

// gvisorSyscallRunscNeeds are calls runsc, its gofer and sentry, and the
// hooks make (root-runner F4_SYSCALLS) that a filter denying them would
// break: ptrace and the mount calls (@debug, @mount), the namespace,
// credential and seccomp setup, and openat2 for the exit hook. The
// readback refuses a filter that denies any.
var gvisorSyscallRunscNeeds = []string{"ptrace", "process_vm_readv", "mount", "umount2", "pivot_root", "chroot", "unshare", "clone", "clone3", "execve", "seccomp", "setuid", "setgid", "setresuid", "setresgid", "capset", "prctl", "openat", "openat2", "sendmsg", "recvmsg", "wait4", "kill", "tgkill"}

// gvisorCapabilities is the measured host bounding set, in kernel order
// (the order systemctl show prints them in).
var gvisorCapabilities = []string{"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_SETGID", "CAP_SETUID", "CAP_SYS_ADMIN", "CAP_SETFCAP"}

// /etc/carlos is on every box and required; the rest are optional ("-"):
// the mailer's secrets, the inference gateway's vendor key, the password
// hashes and the SSH host keys. Nothing in these units reads them (the
// exit hook reads /etc/passwd only). The gateway's database and socket
// directories are under /var and /run, which gvisorEmptied empties.
const gvisorHidden = "/etc/carlos -/etc/carlos-mailer -/etc/carlos-inference -/etc/shadow -/etc/gshadow -/etc/ssh"

// The trees emptied in every runsc unit (F4 round 2, one contract with
// GVisorView): /data (every tenant's data), /opt (every app's build in the
// version store, the platform binary, the runsc sets), /run (every socket
// on the box: the agent's, root's control socket, systemd's private socket
// and D-Bus, the console's and the mailer's; every bundle and app link;
// every container's runsc state) and /var (every rootfs skeleton, the
// build workspaces, the claim authority, the console's database, the
// logs). Each unit's drop-in binds back what it is handed (GVisorView).
// /etc stays: the exit hook reads /etc/passwd; its secrets are in
// gvisorHidden. /proc stays the host's: see the comment on gvisorHardening.
const gvisorEmptied = "/data:ro /opt:ro /run:ro /var:ro"

// GVisorHardening returns a fresh copy of the measured host-unit properties,
// as systemctl show reads them back.
func GVisorHardening() map[string]string {
	properties := make(map[string]string, len(gvisorHardening))
	for _, p := range gvisorHardening {
		properties[p.name] = p.shown
	}
	return properties
}

// GVisorHardeningLines returns the same properties as unit directives, in
// pinned template order.
func GVisorHardeningLines() string {
	var b strings.Builder
	for _, p := range gvisorHardening {
		if p.directive != "" {
			b.WriteString(p.name + "=" + p.directive + "\n")
		}
	}
	return b.String()
}

// GVisorHardeningShown says whether got is systemctl show's reading of the
// pinned property name. Every property is compared exactly, except two
// that are compared as sets (GVisorHardeningSet): the IP deny's entries
// may come in either order, since systemd keeps the list in a hashed set
// whose order changes from boot to boot; and the syscall filter is held
// to its contract (gvisorSyscallFilterShown), not to one systemd's
// expansion of its groups.
func GVisorHardeningShown(name, got string) bool {
	want, ok := GVisorHardening()[name]
	if !ok {
		return false
	}
	switch name {
	case "IPAddressDeny":
		g, w := strings.Fields(got), strings.Fields(want)
		slices.Sort(g)
		slices.Sort(w)
		return slices.Equal(g, w)
	case "SystemCallFilter":
		return gvisorSyscallFilterShown(got)
	}
	return got == want
}

// GVisorHardeningSet says whether the readback compares name as a set
// (GVisorHardeningShown) rather than as the exact string. Both unit
// readbacks, instance control's and the demo build's, ask it.
func GVisorHardeningSet(name string) bool {
	return name == "IPAddressDeny" || name == "SystemCallFilter"
}

// gvisorSyscallFilterShown is the syscall filter's readback contract
// (gvisor follow-ups round 1): a deny-list (the leading ~) that denies
// every name of gvisorSyscallDenyRequired, each bare (with the unit's
// ENOSYS, not an action of its own), and none of gvisorSyscallRunscNeeds,
// with or without an action suffix. Other denied names are tolerated: systemd
// documents that its groups change between versions and builds, and
// libseccomp's name table with them, so a later expansion that denies
// more must not refuse every gVisor start; one that denies less, or
// denies what runsc needs, still does.
func gvisorSyscallFilterShown(got string) bool {
	denied, ok := strings.CutPrefix(got, "~")
	if !ok {
		return false
	}
	// systemd shows a call with an action of its own as name:ACTION
	// (ptrace:EPERM). A required denial must be the bare name, so that it
	// answers SystemCallErrorNumber's ENOSYS; a call runsc needs is
	// refused whatever its action (Astra R2 check).
	entries := strings.Fields(denied)
	for _, name := range gvisorSyscallDenyRequired {
		if !slices.Contains(entries, name) {
			return false
		}
	}
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, ":")
		if slices.Contains(gvisorSyscallRunscNeeds, name) {
			return false
		}
	}
	return true
}
