package media

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What the engine's two containers run (spec §5.5, plan 3 Task 1). The
// image's one binary is EngineEntryPoint; its first argument picks the
// role. A task definition sets both explicitly on each container, entry
// point exactly [EngineEntryPoint] and command exactly [DeadlineCommand]
// or [CodecCommand], and the gate refuses anything else, including an
// entry point left to the image's default (the gate cannot see the
// image's config, only its digest).
//
// This is the contract plan 3 implements: cmd/carlos-media installed at
// /usr/local/bin/carlos-media, dispatching "deadline" and "codec" with no
// further arguments. Every per-run value reaches the containers as an
// environment variable in the run's container overrides (DeadlineEnv and
// ExpiryEnv on deadline, PayloadEnv on codec), never as an argument, so
// no argument varies per run and the command is compared whole.
const (
	EngineEntryPoint = "/usr/local/bin/carlos-media"
	DeadlineCommand  = "deadline"
	CodecCommand     = "codec"
)

// TaskDefinition is what the refusal gate reads of one ECS task
// definition revision (spec §5.5). Plan 3's adapter fills it from
// DescribeTaskDefinition and caches the verdict per revision ARN.
type TaskDefinition struct {
	ARN             string // the revision; Misconfigured.Revision
	TaskRoleARN     string // taskRoleArn; must be empty
	PIDMode         string // pidMode; must be empty
	CPUArchitecture string // runtimePlatform.cpuArchitecture; must be ARM64
	Containers      []ContainerDef
}

// ContainerDef is one container definition of a TaskDefinition.
//
// The adapter must fill the booleans conservatively, because the gate
// cannot see what they summarise: DropsAll is true only when
// linuxParameters.capabilities.drop holds ALL and add is empty, and
// Volumes is every volume the container can reach, which is each mount
// point's source volume plus those of any container its volumesFrom
// names. RestartPolicy is true when the definition's
// restartPolicy.enabled is true; the adapter must fill it from the task
// definition, because a deadline container ECS restarts in place never
// ends the task. StopTimeout is nil when the definition sets none.
// EntryPoint and Command are the definition's entryPoint and command as
// written, nil when unset.
type ContainerDef struct {
	Name, Image, User                 string
	Essential, ReadOnlyRoot, DropsAll bool
	RestartPolicy                     bool
	StopTimeout                       *int
	DependsOn                         []Dependency
	Volumes                           []string
	EntryPoint, Command               []string
}

// Dependency is one dependsOn entry: the container waited for and the
// condition (START, COMPLETE, SUCCESS or HEALTHY).
type Dependency struct{ Container, Condition string }

// gateCheck is one check after containers, in the order the gate runs
// them. ok answers whether the revision passes it.
type gateCheck struct {
	check string
	ok    func(td TaskDefinition, deadline, codec ContainerDef) bool
}

// gateChecks are the refusal gate's checks after containers, in order;
// the first one a revision fails names its refusal.
var gateChecks = []gateCheck{
	{"essential", gateEssential},
	{"depends_on", gateDependsOn},
	{"stop_timeout", gateStopTimeout},
	{"task_role", gateTaskRole},
	{"pid_mode", gatePIDMode},
	{"shared_volume", gateSharedVolume},
	{"image", gateImage},
	{"user", gateUser},
	{"read_only", gateReadOnly},
	{"capabilities", gateCapabilities},
	{"arm64", gateARM64},
	{"command", gateCommand},
	{"restart_policy", gateRestartPolicy},
}

// CheckTaskDefinition is the refusal gate (spec §5.5, astra R6-1): nil
// when the revision keeps the deadline's bound, else *Misconfigured
// naming the first check it fails. It never answers any other error, so
// a caller can map *Misconfigured to engine_misconfigured and anything
// else to a transport failure (pre-flight F13).
//
// The checks, in order: containers (exactly deadline and codec),
// essential (both), depends_on (codec on deadline with START and nothing
// else; deadline on nothing), stop_timeout (both exactly 30 s, the stop
// grace), task_role (none), pid_mode (none), shared_volume (deadline
// mounts no volume at all), image (one image for both, pinned by digest),
// user (both an explicit numeric uid:gid, each in 1..2^31-1), read_only
// (both), capabilities (both drop ALL), arm64, command (each container
// runs exactly its role: EngineEntryPoint with DeadlineCommand or
// CodecCommand), restart_policy (neither restarts in place).
func CheckTaskDefinition(td TaskDefinition) error {
	deadline, codec, ok := gateContainers(td.Containers)
	if !ok {
		return &Misconfigured{Revision: td.ARN, Check: "containers"}
	}
	for _, g := range gateChecks {
		if !g.ok(td, deadline, codec) {
			return &Misconfigured{Revision: td.ARN, Check: g.check}
		}
	}
	return nil
}

// gateContainers answers the deadline and codec containers when the
// definition holds exactly those two and nothing else.
func gateContainers(cs []ContainerDef) (deadline, codec ContainerDef, ok bool) {
	var seenDeadline, seenCodec bool
	for _, c := range cs {
		switch {
		case c.Name == ContainerDeadline && !seenDeadline:
			deadline, seenDeadline = c, true
		case c.Name == ContainerCodec && !seenCodec:
			codec, seenCodec = c, true
		default:
			return deadline, codec, false
		}
	}
	return deadline, codec, seenDeadline && seenCodec
}

func gateEssential(_ TaskDefinition, d, c ContainerDef) bool {
	return d.Essential && c.Essential
}

// gateDependsOn: codec cannot start before the timer runs, and nothing
// holds the timer back.
func gateDependsOn(_ TaskDefinition, d, c ContainerDef) bool {
	return len(d.DependsOn) == 0 &&
		len(c.DependsOn) == 1 &&
		c.DependsOn[0] == Dependency{Container: ContainerDeadline, Condition: "START"}
}

func gateStopTimeout(_ TaskDefinition, d, c ContainerDef) bool {
	want := int(StopGrace / time.Second)
	return d.StopTimeout != nil && *d.StopTimeout == want &&
		c.StopTimeout != nil && *c.StopTimeout == want
}

func gateTaskRole(td TaskDefinition, _, _ ContainerDef) bool { return td.TaskRoleARN == "" }

func gatePIDMode(td TaskDefinition, _, _ ContainerDef) bool { return td.PIDMode == "" }

// gateSharedVolume: deadline only sleeps, so it mounts nothing. Volume
// names prove nothing about storage (two names can be backed by one EFS
// file system), so refusing every volume on deadline is what keeps the
// two containers from sharing one; codec's own volumes are allowed.
func gateSharedVolume(_ TaskDefinition, d, _ ContainerDef) bool {
	return len(d.Volumes) == 0
}

// gateImage: one image for both, and its reference ends in a full sha256
// digest, so no tag can move under the revision.
func gateImage(_ TaskDefinition, d, c ContainerDef) bool {
	if d.Image != c.Image {
		return false
	}
	i := strings.Index(c.Image, "@sha256:")
	if i <= 0 {
		return false
	}
	digest := c.Image[i+len("@sha256:"):]
	if len(digest) != 64 {
		return false
	}
	for _, r := range digest {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// gateUser: both containers name an explicit numeric uid:gid. A name
// resolves in the image's /etc/passwd, which the gate cannot see, and a
// user with no group runs with gid 0 when its uid has no passwd entry,
// so neither is accepted.
func gateUser(_ TaskDefinition, d, c ContainerDef) bool {
	return numericUser(d.User) && numericUser(c.User)
}

// numericUser answers whether user is "uid:gid", both decimal digits
// only and each in 1..2^31-1.
func numericUser(user string) bool {
	uid, gid, ok := strings.Cut(user, ":")
	return ok && numericID(uid) && numericID(gid)
}

func numericID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n >= 1 && n <= math.MaxInt32
}

func gateReadOnly(_ TaskDefinition, d, c ContainerDef) bool {
	return d.ReadOnlyRoot && c.ReadOnlyRoot
}

func gateCapabilities(_ TaskDefinition, d, c ContainerDef) bool {
	return d.DropsAll && c.DropsAll
}

func gateARM64(td TaskDefinition, _, _ ContainerDef) bool { return td.CPUArchitecture == "ARM64" }

// gateCommand: each container runs its own role of the engine binary
// and nothing else. A revision that points deadline at another role, or
// at any argument list that might not exit, would loosen the bound.
func gateCommand(_ TaskDefinition, d, c ContainerDef) bool {
	entry := []string{EngineEntryPoint}
	return slices.Equal(d.EntryPoint, entry) && slices.Equal(d.Command, []string{DeadlineCommand}) &&
		slices.Equal(c.EntryPoint, entry) && slices.Equal(c.Command, []string{CodecCommand})
}

// gateRestartPolicy: neither container restarts in place. A restarting
// deadline exits without ending the task, so codec would run past the
// bound; codec restarting would rerun a job inside one execution.
func gateRestartPolicy(_ TaskDefinition, d, c ContainerDef) bool {
	return !d.RestartPolicy && !c.RestartPolicy
}
