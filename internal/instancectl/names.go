// Package instancectl is the root instance-control channel of the
// isolated-exec design (§5) and the names everything on both sides of it
// agrees on: unit and slice names keyed by the bounded instance identifier,
// the launch file the trampoline reads (§6.2), the advisory exit record
// (§6.5) and the probe's verdict (§8.5).
//
// The names live in one package because three programs and two services
// build them: the agent (plan 3) composes launch files and requests, the
// control service builds unit names from validated hosts, and the
// in-namespace programs read files keyed by the same identifier. A
// disagreement between any two of them would be a unit that never starts
// or a record nobody finds.
package instancectl

import (
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/execsandbox"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Role is which template unit a request or a file is about.
type Role string

const (
	RoleRun Role = "run"
	// RoleGVisorRun is a discovery kind, never an accepted request role.
	RoleGVisorRun Role = "gvisor-run"
	RoleSeed      Role = "seed"
	RoleSidecar   Role = "sidecar"
	// RoleCmd is one `carlos run` command (run spec §5.4). "run" is the
	// serving role already, so the command's role is cmd.
	RoleCmd Role = "cmd"
	// RoleWorker is one declared worker process of a rootfs release. It
	// has a rootfs template only, never a binary unit (UnitName answers ""
	// for it).
	RoleWorker Role = "worker"
	// RoleTTY is one interactive session (rootfs apps design §5.10): a
	// command whose stdio is a pty the agent holds. It has a binary
	// template and a rootfs one, as cmd does.
	RoleTTY Role = "tty"
)

// ParseRole accepts exactly the six literals.
func ParseRole(s string) (Role, bool) {
	switch Role(s) {
	case RoleRun, RoleSeed, RoleSidecar, RoleCmd, RoleWorker, RoleTTY:
		return Role(s), true
	}
	return "", false
}

// OneShot reports whether a role's unit runs one command to its end and
// stays loaded until the agent has read the result: cmd and tty.
func OneShot(r Role) bool { return r == RoleCmd || r == RoleTTY }

// Escape is systemd-escape(1)'s rule for a unit instance name: "/" becomes
// "-", a leading "." becomes "\x2e", and every byte outside [a-zA-Z0-9:_.]
// becomes "\x" plus two lowercase hex digits. For the identifiers this
// platform produces (hosts are [a-z0-9.-], a hashed identifier adds a
// leading underscore) that means "-" becomes "\x2d" and nothing else
// changes; the general rule is kept so an unexpected byte can never yield
// a name systemd refuses to load.
func Escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '/':
			b.WriteByte('-')
		case i == 0 && c == '.':
			b.WriteString(`\x2e`)
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == ':', c == '_', c == '.':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	return b.String()
}

// The five binary template prefixes. A unit under any of them is the
// platform's to start, stop and sweep; nothing else is (design §5.3).
const (
	UnitPrefixRun     = "carlos-instance@"
	UnitPrefixGVisor  = "carlos-instance-gvisor@"
	UnitPrefixSeed    = "carlos-instance-seed@"
	UnitPrefixSidecar = "carlos-instance-sidecar@"
	UnitPrefixCmd     = "carlos-instance-cmd@"
	UnitPrefixTTY     = "carlos-instance-tty@"
)

// The rootfs templates and the rootfs probe unit. A rootfs instance has
// its own templates, never the binary ones: IsRootfsUnit tells them apart
// by name alone.
const (
	UnitPrefixRootfs       = "carlos-instance-rootfs@"
	UnitPrefixRootfsGen    = "carlos-instance-rootfs-gen@"
	UnitPrefixRootfsWorker = "carlos-instance-rootfs-worker@"
	UnitPrefixRootfsCmd    = "carlos-instance-rootfs-cmd@"
	UnitPrefixRootfsTTY    = "carlos-instance-rootfs-tty@"
	RootfsProbeUnit        = "carlos-instance-rootfs-probe.service"
)

// CmdExeApp and CmdExeLive are the cmd template's executable mount
// sources under <ExeRoot>/<instance id>, apart from the app and live the
// other original templates bind (merge ruling M4). They are bound at the
// same places in the namespace, /opt/carlos/app and /opt/carlos/live.
const (
	CmdExeApp  = "cmd-app"
	CmdExeLive = "cmd-live"
)

// TTYExeApp and TTYExeLive are the tty template's own executable mount
// sources, as CmdExeApp and CmdExeLive are the cmd template's: a session
// and a command starting on different builds never repoint each other's.
const (
	TTYExeApp  = "tty-app"
	TTYExeLive = "tty-live"
)

// TTYHello is the one payload sent with the pty fd over the session's
// socket.
const TTYHello = "carlos-tty/1"

// prefixFor is the binary template of a role. It stays binary-only: a
// worker has no binary template, so it answers "" rather than falling to
// the run prefix (preflight 1.1), which would name the host's run unit.
func prefixFor(role Role) string {
	switch role {
	case RoleSeed:
		return UnitPrefixSeed
	case RoleSidecar:
		return UnitPrefixSidecar
	case RoleCmd:
		return UnitPrefixCmd
	case RoleTTY:
		return UnitPrefixTTY
	case RoleWorker, roleGen, roleProbe, roleBuild, RoleGVisorRun:
		return ""
	}
	return UnitPrefixRun
}

// UnitName is the template instance for a role and a host:
// carlos-instance[-seed|-sidecar|-cmd|-tty]@<Escape(InstanceID(host))>.service.
// It is "" for RoleWorker, which has no binary unit; a caller handed ""
// refuses.
func UnitName(role Role, host string) string {
	prefix := prefixFor(role)
	if prefix == "" {
		return ""
	}
	return prefix + Escape(provision.InstanceID(host)) + ".service"
}

// SliceName is the per-host slice every role of a host runs in (design
// §4.3): carlos-instances-<Escape(InstanceID(host))>.slice.
func SliceName(host string) string {
	return "carlos-instances-" + Escape(provision.InstanceID(host)) + ".slice"
}

// SliceControlGroup is host's slice as a path under the cgroup root
// (carlos.slice/carlos-instances.slice/<slice>), for a cgroupfs read.
func SliceControlGroup(host string) string {
	return path.Join(parentSlices, SliceName(host))
}

// RunUnitControlGroup is the host's run unit cgroup, relative to the
// cgroup root: <parentSlices>/<SliceName>/<UnitName(RoleRun)>. The offline
// move round reads the host's slice from it. It was ClaimUnitControlGroup
// until claims cleanup R1, which keeps that name as a delegate for the
// claim code.
func RunUnitControlGroup(host string) string {
	return path.Join(parentSlices, SliceName(host), UnitName(RoleRun, host))
}

// UnitPrefixGen is the generation template (zero-downtime deploys spec
// §7.6): one instance per spawn of a host's run role. The four templates
// above stay for every box and binary still running them.
const UnitPrefixGen = "carlos-instance-gen@"

// GenInstance is the generation template's unescaped instance string,
// "<iid>:<n>" (%I inside the unit). No instance ID holds ':'.
func GenInstance(host string, n uint64) string {
	return provision.InstanceID(host) + ":" + strconv.FormatUint(n, 10)
}

// ParseGenInstance splits "<iid>:<n>", the trampoline's and the exit
// writer's half of §7.6. n is canonical decimal and never 0. iid is
// non-empty and holds no ':', '/' or NUL, and is neither "." nor "..".
func ParseGenInstance(s string) (iid string, n uint64, ok bool) {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 {
		return "", 0, false
	}
	iid, num := s[:i], s[i+1:]
	n, err := strconv.ParseUint(num, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != num {
		return "", 0, false
	}
	if !validInstanceIDPart(iid) {
		return "", 0, false
	}
	return iid, n, true
}

// validInstanceIDPart is the rule every "<iid><sep><suffix>" parser applies
// to its iid: non-empty, no ':', '/' or NUL, and neither "." nor "..".
func validInstanceIDPart(iid string) bool {
	return iid != "" && !strings.ContainsAny(iid, ":/\x00") && iid != "." && iid != ".."
}

// GenUnitName is carlos-instance-gen@<Escape(GenInstance(host, n))>.service.
func GenUnitName(host string, n uint64) string {
	return GenUnitNameOf(provision.InstanceID(host), n)
}

// GenUnitNameOf is GenUnitName keyed by the instance ID, for a name read
// back from a generation's files (ParseGenKey), where no host is known.
func GenUnitNameOf(iid string, n uint64) string {
	return UnitPrefixGen + Escape(iid+":"+strconv.FormatUint(n, 10)) + ".service"
}

// ParseGenUnitName recognises a generation unit and returns its ESCAPED
// instance ID (systemd reports names escaped) and its generation.
func ParseGenUnitName(unit string) (esc string, n uint64, ok bool) {
	body, found := strings.CutSuffix(unit, ".service")
	if !found {
		return "", 0, false
	}
	inst, found := strings.CutPrefix(body, UnitPrefixGen)
	if !found {
		return "", 0, false
	}
	return ParseGenInstance(inst)
}

// GenKeyOf and GenKey key a generation's files: its executable mount
// directory and its log socket (spec §7.6). It is "<iid>@<n>", not the
// unit's "<iid>:<n>", because ':' is BindPaths='s field separator. No host
// and no instance ID holds '@', so a key never meets a legacy name.
func GenKeyOf(iid string, n uint64) string { return iid + "@" + strconv.FormatUint(n, 10) }

func GenKey(host string, n uint64) string { return GenKeyOf(provision.InstanceID(host), n) }

// ParseGenKey is GenKeyOf's inverse, under ParseGenInstance's rules: n is
// canonical decimal and never 0, and iid is non-empty and holds no '@',
// ':', '/' or NUL. A host's own directory under the exe root has no '@',
// so it is never a generation key.
func ParseGenKey(key string) (iid string, n uint64, ok bool) {
	i := strings.LastIndexByte(key, '@')
	if i <= 0 || strings.ContainsRune(key[:i], '@') {
		return "", 0, false
	}
	return ParseGenInstance(key[:i] + ":" + key[i+1:])
}

// GenLogSocket is the generation's run log socket:
// /run/carlos/logs/<GenKey>.run.sock.
func GenLogSocket(host string, n uint64) string {
	return filepath.Join(provision.SocketDir, "logs", GenKey(host, n)+".run.sock")
}

// RootfsUnitName is the rootfs template instance for RoleRun, RoleCmd or
// RoleTTY: carlos-instance-rootfs[-cmd|-tty]@<Escape(InstanceID(host))>.service.
// It is "" for any other role: seed and sidecar have no rootfs template,
// and a worker's unit is WorkerUnitName.
func RootfsUnitName(role Role, host string) string {
	var prefix string
	switch role {
	case RoleRun:
		prefix = UnitPrefixRootfs
	case RoleCmd:
		prefix = UnitPrefixRootfsCmd
	case RoleTTY:
		prefix = UnitPrefixRootfsTTY
	default:
		return ""
	}
	return prefix + Escape(provision.InstanceID(host)) + ".service"
}

// RootfsGenUnitName is generation n of a rootfs host's run role:
// carlos-instance-rootfs-gen@<Escape(GenInstance(host, n))>.service.
func RootfsGenUnitName(host string, n uint64) string {
	return RootfsGenUnitNameOf(provision.InstanceID(host), n)
}

// RootfsGenUnitNameOf is RootfsGenUnitName keyed by the instance ID.
func RootfsGenUnitNameOf(iid string, n uint64) string {
	return UnitPrefixRootfsGen + Escape(iid+":"+strconv.FormatUint(n, 10)) + ".service"
}

// ParseRootfsGenUnitName recognises a rootfs generation unit and returns
// its ESCAPED instance ID and its generation, under ParseGenInstance's
// rules.
func ParseRootfsGenUnitName(unit string) (esc string, n uint64, ok bool) {
	body, found := strings.CutSuffix(unit, ".service")
	if !found {
		return "", 0, false
	}
	inst, found := strings.CutPrefix(body, UnitPrefixRootfsGen)
	if !found {
		return "", 0, false
	}
	return ParseGenInstance(inst)
}

// WorkerInstance is the worker template's unescaped instance string,
// "<iid>:<name>" (%I inside the unit). No instance ID holds ':'.
func WorkerInstance(iid, name string) string { return iid + ":" + name }

// ParseWorkerInstance splits "<iid>:<name>" at the last ':'. name is a
// release.ValidWorkerName, which starts with a letter, so a generation's
// "<iid>:<n>" is never a worker; iid follows ParseGenInstance's rules.
func ParseWorkerInstance(s string) (iid, name string, ok bool) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return "", "", false
	}
	iid, name = s[:i], s[i+1:]
	if !validInstanceIDPart(iid) || !release.ValidWorkerName(name) {
		return "", "", false
	}
	return iid, name, true
}

// WorkerUnitName is a worker's unit:
// carlos-instance-rootfs-worker@<Escape(WorkerInstance(iid, name))>.service.
func WorkerUnitName(host, name string) string {
	return WorkerUnitNameOf(provision.InstanceID(host), name)
}

// WorkerUnitNameOf is WorkerUnitName keyed by the instance ID.
func WorkerUnitNameOf(iid, name string) string {
	return UnitPrefixRootfsWorker + Escape(WorkerInstance(iid, name)) + ".service"
}

// ParseWorkerUnitName recognises a worker unit and returns its ESCAPED
// instance ID and its (unescaped) worker name. Only the canonical escape
// of a valid worker instance is accepted: a name WorkerUnitNameOf could
// not have built is not ours.
func ParseWorkerUnitName(unit string) (esc, name string, ok bool) {
	body, found := strings.CutSuffix(unit, ".service")
	if !found {
		return "", "", false
	}
	inst, found := strings.CutPrefix(body, UnitPrefixRootfsWorker)
	if !found {
		return "", "", false
	}
	raw, valid := Unescape(inst)
	if !valid {
		return "", "", false
	}
	iid, name, ok := ParseWorkerInstance(raw)
	if !ok || Escape(WorkerInstance(iid, name)) != inst {
		return "", "", false
	}
	return Escape(iid), name, true
}

// WorkerKeyOf and WorkerKey key a worker's files, its executable mount
// directory and its log socket: "<iid>@<name>", for GenKey's reason (':'
// is BindPaths='s field separator). A generation key's suffix is digits
// and a worker name starts with a letter, so the two never meet, and a
// host's own directory has no '@'.
func WorkerKeyOf(iid, name string) string { return iid + "@" + name }

func WorkerKey(host, name string) string { return WorkerKeyOf(provision.InstanceID(host), name) }

// ParseWorkerKey is WorkerKeyOf's inverse: split at the last '@', no
// second '@' in iid, then ParseWorkerInstance's rules.
func ParseWorkerKey(key string) (iid, name string, ok bool) {
	i := strings.LastIndexByte(key, '@')
	if i < 0 || strings.ContainsRune(key[:i], '@') {
		return "", "", false
	}
	iid, name = key[:i], key[i+1:]
	if !validInstanceIDPart(iid) || !release.ValidWorkerName(name) {
		return "", "", false
	}
	return iid, name, true
}

// WorkerLogSocket is a worker's log socket:
// /run/carlos/logs/<WorkerKey>.worker.sock.
func WorkerLogSocket(host, name string) string {
	return filepath.Join(provision.SocketDir, "logs", WorkerKey(host, name)+".worker.sock")
}

// WorkerSliceName is a capped worker's own slice (process sizes, spec
// §6.3): carlos-instances-<Escape(WorkerInstance(iid, name))>.slice. Escape
// emits a raw "-" only for "/", which neither part holds, so systemd reads
// it as a child of carlos-instances.slice: a sibling of the copy's
// SliceName, inheriting nothing from it.
func WorkerSliceName(host, worker string) string {
	return WorkerSliceNameOf(provision.InstanceID(host), worker)
}

// WorkerSliceNameOf is WorkerSliceName keyed by the DECODED instance ID;
// ParseWorkerUnitName's escaped one would be escaped twice.
func WorkerSliceNameOf(iid, worker string) string {
	return "carlos-instances-" + Escape(WorkerInstance(iid, worker)) + ".slice"
}

// ParseWorkerSliceName recognises a worker slice and returns its decoded
// instance ID and worker name. Only the name WorkerSliceNameOf builds is
// accepted; a copy's slice is not a worker slice.
func ParseWorkerSliceName(slice string) (iid, worker string, ok bool) {
	body, found := strings.CutSuffix(slice, ".slice")
	if !found {
		return "", "", false
	}
	esc, found := strings.CutPrefix(body, "carlos-instances-")
	if !found {
		return "", "", false
	}
	raw, valid := Unescape(esc)
	if !valid {
		return "", "", false
	}
	iid, worker, ok = ParseWorkerInstance(raw)
	if !ok || Escape(WorkerInstance(iid, worker)) != esc {
		return "", "", false
	}
	return iid, worker, true
}

// CopySliceOf is the copy's slice of a worker slice, and any other name
// unchanged.
func CopySliceOf(slice string) string {
	iid, _, ok := ParseWorkerSliceName(slice)
	if !ok {
		return slice
	}
	return "carlos-instances-" + Escape(iid) + ".slice"
}

// IsRootfsUnit reports whether unit is an instance of any rootfs
// template. The probe unit and the templates themselves are not.
func IsRootfsUnit(unit string) bool {
	body, found := strings.CutSuffix(unit, ".service")
	if !found {
		return false
	}
	for _, prefix := range []string{UnitPrefixRootfs, UnitPrefixRootfsGen, UnitPrefixRootfsWorker, UnitPrefixRootfsCmd, UnitPrefixRootfsTTY} {
		if inst, found := strings.CutPrefix(body, prefix); found && inst != "" {
			return true
		}
	}
	return false
}

// Unescape is Escape's inverse for the names this platform produces:
// "\xHH" becomes the byte and "-" becomes "/". It reports false on a
// malformed escape.
func Unescape(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '-':
			b.WriteByte('/')
		case c == '\\':
			if i+3 >= len(s) || s[i+1] != 'x' {
				return "", false
			}
			v, err := strconv.ParseUint(s[i+2:i+4], 16, 8)
			if err != nil {
				return "", false
			}
			b.WriteByte(byte(v))
			i += 3
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// ParseUnitName recognises the instances of the binary and rootfs
// templates and returns the role and the ESCAPED identifier (systemd
// reports names escaped). Anything else, including a template with no
// instance, is not ours.
func ParseUnitName(unit string) (Role, string, bool) {
	if !strings.HasSuffix(unit, ".service") {
		return "", "", false
	}
	if esc, _, ok := ParseGenUnitName(unit); ok {
		// A generation unit runs in its host's slice, as the run role.
		return RoleRun, esc, true
	}
	if esc, _, ok := ParseRootfsGenUnitName(unit); ok {
		return RoleRun, esc, true
	}
	if esc, _, ok := ParseWorkerUnitName(unit); ok {
		return RoleWorker, esc, true
	}
	body := strings.TrimSuffix(unit, ".service")
	// The longer prefixes first. carlos-instance-rootfs@ is not a prefix of
	// carlos-instance@, but the order stays explicit so no future prefix
	// can be shadowed by a shorter one.
	for _, p := range []struct {
		prefix string
		role   Role
	}{
		{UnitPrefixSeed, RoleSeed}, {UnitPrefixSidecar, RoleSidecar}, {UnitPrefixCmd, RoleCmd}, {UnitPrefixTTY, RoleTTY},
		{UnitPrefixRootfsCmd, RoleCmd}, {UnitPrefixRootfsTTY, RoleTTY}, {UnitPrefixRootfs, RoleRun},
		{UnitPrefixRun, RoleRun}, {UnitPrefixGVisor, RoleGVisorRun},
	} {
		if strings.HasPrefix(body, p.prefix) {
			esc := strings.TrimPrefix(body, p.prefix)
			if esc == "" {
				return "", "", false
			}
			return p.role, esc, true
		}
	}
	return "", "", false
}

// LaunchSchema is the launch-file schema of a binary launch.
const LaunchSchema = 1

// LaunchSchemaRootfs is the tenant-side launch file of a rootfs launch:
// env only, no argv. What runs is root's to say (RootfsLaunch), never the
// instance directory's.
const LaunchSchemaRootfs = 2

// Launch is what the agent writes into the instance directory before a
// start and what the trampoline execs (design §6.2). Env is the complete
// environment, one entry per key, exactly as the agent composed it; the
// trampoline parses nothing.
type Launch struct {
	Schema int      `json:"schema"`
	Host   string   `json:"host"`
	Argv   []string `json:"argv"` // empty under LaunchSchemaRootfs
	Env    []string `json:"env"`
	// Runtime is registry.RuntimeRootfsV1 under LaunchSchemaRootfs.
	Runtime string `json:"runtime,omitempty"`
	// Process is the manifest process this launch is.
	Process string `json:"process,omitempty"`
}

// RootfsLaunchSchema is the only RootfsLaunch schema this release
// understands.
const RootfsLaunchSchema = 1

// RootfsLaunchPath is where a rootfs unit sees its RootfsLaunch, bound
// read-only from the control service's exe root.
const RootfsLaunchPath = "/opt/carlos/launch.json"

// RootfsLaunch is the root-resolved half of a rootfs launch (C4): the
// control service writes it under its exe root from the staged manifest,
// so the instance can read what it runs and never choose it.
type RootfsLaunch struct {
	Schema     int               `json:"schema"`
	Host       string            `json:"host"`
	Process    string            `json:"process"`
	Argv       []string          `json:"argv"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Version    string            `json:"version"`
	Digest     string            `json:"digest"`
	// JIT is the manifest's jit (R11): root's record of why the unit
	// lacks MemoryDenyWriteExecute.
	JIT bool `json:"jit,omitempty"`
}

// StagedImage is what the agent names on a rootfs start: the staged image
// and the process to run from its manifest, or an operator argv for a cmd.
type StagedImage struct {
	Path, Version, Digest string
	Process               string
	Argv                  []string
}

// ErrStagedImage is root refusing to start a staged image it cannot vouch
// for. Nothing is mounted.
var ErrStagedImage = errors.New("instancectl: staged image refused")

// The exe layout of one rootfs start:
// <ExeRoot>/<key>/rootfs/<role>/{image, launch.json, resolv.conf}.
const (
	RootfsExeDirName = "rootfs"
	RootfsExeImage   = "image"
	RootfsExeLaunch  = "launch.json"
	RootfsExeResolv  = "resolv.conf"
)

// RootfsExeDir is <root>/<key>/rootfs/<role>, where key is a host's
// instance ID, a GenKey or a WorkerKey.
func RootfsExeDir(root, key string, role Role) string {
	return filepath.Join(root, key, RootfsExeDirName, string(role))
}

// RootfsReadyPath is the control service's rootfs readiness verb.
const RootfsReadyPath = "/ready/rootfs"

// The box's own addresses, as a probe is handed them (#367): root writes
// probeBoxAddrs, one address per line, to ProbeBoxAddrsName under the
// probe's exe layout (<ExeRoot>/_probe/rootfs/run/ for the rootfs probe;
// <ExeRoot>/_probe/ for the binary probe), and the probe unit
// binds it read-only at BoxAddrsPath, where its box-addr line reads it.
const (
	BoxAddrsPath      = "/opt/carlos/box-addrs"
	ProbeBoxAddrsName = "box-addrs"
	// BoxAddrFenceMark follows an address in box-addrs when the edge fence
	// exempts it (#990): the probe then expects the edge to answer there.
	BoxAddrFenceMark = "edge"
)

// ProbePtsPrivateEnv is the binary probe unit's advertisement that its
// namespace hides /dev/pts: Environment=CARLOS_PROBE_PTS_PRIVATE=1 in
// carlos-instance-probe.service, outside the shared block. A roll replaces
// the binary before it installs the units, so a new probe can run under an
// old probe unit; it enforces pts-private only when its unit says "1"
// (rootfs Plan 6, Task 5 fix round 1). The rootfs probe always enforces.
const ProbePtsPrivateEnv = "CARLOS_PROBE_PTS_PRIVATE"

// ProbeSyscallFilterEnv is both probe units' advertisement that they carry
// the tenant syscall filter (#527 Q5): Environment=CARLOS_PROBE_SYSCALL_FILTER=1,
// outside the shared blocks. As with ProbePtsPrivateEnv, a roll can run a
// new probe under an old unit, so the syscall-filter line is enforced only
// when the unit says "1" and is unverified otherwise.
const ProbeSyscallFilterEnv = "CARLOS_PROBE_SYSCALL_FILTER"

// RootfsProbeMarker is the file at the root of the probe image
// (BuildProbeImage): the rootfs probe's root-image line finds it there
// when its root is that image and not the host's or another's.
const RootfsProbeMarker = "/.carlos-rootfs-probe"

// LaunchFileName is "launch.<role>.json" inside the instance directory.
func LaunchFileName(role Role) string { return "launch." + string(role) + ".json" }

// GenLaunchFileName is generation n's launch file in the instance
// directory: "launch.gen.<n>.json".
func GenLaunchFileName(n uint64) string { return "launch.gen." + strconv.FormatUint(n, 10) + ".json" }

// WorkerLaunchFileName is a worker's launch file in the instance
// directory: "launch.worker.<name>.json".
func WorkerLaunchFileName(name string) string { return "launch.worker." + name + ".json" }

// ExitRecord is the advisory record the unit's ExecStopPost leaves in the
// instance's run directory (design §6.5). It decides the wording of the
// member-facing event line and nothing else.
type ExitRecord struct {
	Invocation string    `json:"invocation"`
	Result     string    `json:"result"`
	Code       string    `json:"code"`
	Status     string    `json:"status"`
	At         time.Time `json:"at"`
}

// ExitRecordName is "exit.<role>.<invocation>.json".
func ExitRecordName(role Role, invocation string) string {
	return "exit." + string(role) + "." + invocation + ".json"
}

// GenExitRecordName is generation n's exit record: "exit.gen.<n>.<inv>.json".
// It is never under "exit.run.", which prepare sweeps for the run role.
func GenExitRecordName(n uint64, invocation string) string {
	return GenExitPrefix(n) + invocation + ".json"
}

// GenExitPrefix is every exit record of generation n.
func GenExitPrefix(n uint64) string { return "exit.gen." + strconv.FormatUint(n, 10) + "." }

// WorkerExitRecordName is a worker's exit record:
// "exit.worker.<name>.<inv>.json". It is never under "exit.run.".
func WorkerExitRecordName(name, invocation string) string {
	return WorkerExitPrefix(name) + invocation + ".json"
}

// WorkerExitPrefix is every exit record of the named worker.
func WorkerExitPrefix(name string) string { return "exit.worker." + name + "." }

// ProbeDirName is the instance directory the readiness probe runs in. It
// starts with an underscore, which no valid host does, so it can never
// collide with a real instance's directory.
const ProbeDirName = "_probe"

// VerdictLine is one check of the readiness probe (design §8.5). Verdict is
// "ok", "unverified" or "fail"; only "fail" blocks readiness.
type VerdictLine struct {
	Check   string `json:"check"`
	Verdict string `json:"verdict"`
	Detail  string `json:"detail,omitempty"`
}

// ProbeReport is what the probe prints and what /ready answers with.
type ProbeReport struct {
	Sandbox     execsandbox.Effective `json:"sandbox,omitempty"`
	ExecSandbox *execsandbox.State    `json:"exec_sandbox,omitempty"`
	Ready       bool                  `json:"ready"`
	Lines       []VerdictLine         `json:"lines"`
	Nonce       string                `json:"nonce,omitempty"`
	// EdgeFence is the edge fence's state (#990), added by /ready from the
	// deny last applied; the probe never sets it. Absent from an older
	// control service.
	EdgeFence *EdgeFenceReport `json:"edge_fence,omitempty"`
	// WorkerSlices is the process sizes capability (#1743, spec §6.3):
	// this control service starts a worker in its own slice when /start
	// carries worker_memory_max. True on every GET /ready/rootfs answer;
	// absent from an older control service, which the agent must not send
	// the parameter to.
	WorkerSlices bool `json:"worker_slices,omitempty"`
}

// EdgeFenceReport is whether instances on this box can call other apps on
// it through the edge (#990): State is EdgeFenceOn or EdgeFenceOff, and
// Reason says why when it is off. It reports what root applied, never a
// routing outcome root did not observe (review round 1, P2).
type EdgeFenceReport struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// The edge fence report's states.
const (
	EdgeFenceOn  = "on"
	EdgeFenceOff = "off"
)

// BuildHeader carries the control service's version.Build on every /ready
// answer (#256). The agent compares it with its own: both are meant to be
// /opt/carlos/carlos, and a service that reports another build, or none
// (a release before this header), is one carlos system apply or the roll
// script left running across a binary change. Nested wakes refuse until
// it is restarted, with that as the reason.
const BuildHeader = "X-Carlos-Build"

// Responses of the control verbs (design §5.3).
type StartResponse struct {
	Unit         string                `json:"unit,omitempty"`
	Sandbox      execsandbox.Effective `json:"sandbox,omitempty"`
	InvocationID string                `json:"invocation_id"`
	// Slice is the worker slice a capped worker was started in (process
	// sizes, spec §6.3). Absent for every other start, which runs in the
	// copy's slice.
	Slice string `json:"slice,omitempty"`
}

type SeedResponse struct {
	Unit         string                `json:"unit,omitempty"`
	Sandbox      execsandbox.Effective `json:"sandbox,omitempty"`
	InvocationID string                `json:"invocation_id"`
	Result       string                `json:"result"`
	Status       string                `json:"status"`
	Code         string                `json:"code"`
}

// CmdStatus is GET /cmd/{host}'s answer (run spec §5.4). State is running,
// done once the named invocation's main process has exited (active
// (exited), failed, or inactive after a stop), or gone when the unit's
// invocation is another one or none. Result, Status and Code are systemd's
// Result, ExecMainStatus and ExecMainCode as `systemctl show` prints them.
type CmdStatus struct {
	State        string `json:"state"`
	InvocationID string `json:"invocation_id"`
	Result       string `json:"result"`
	Status       string `json:"status"`
	Code         string `json:"code"`
}

const (
	CmdRunning = "running"
	CmdDone    = "done"
	CmdGone    = "gone"
)

type SweepResponse struct {
	Units  []string          `json:"units"`
	Failed map[string]string `json:"failed,omitempty"`
}
