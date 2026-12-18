package instancectl

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/edgefence"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/systemd"
	"github.com/carlosframework/platform/internal/version"
)

// Server is the root instance-control service (design §5). It does four
// things and nothing else: starts, stops and sweeps the four templates'
// instances, sets a host slice's memory tier and egress allow (#328)
// before a start, runs the readiness probe, and answers /ready. Every
// systemctl argument it passes is built from a validated host by
// UnitName/SliceName, and every allowed address comes from the egress
// source; nothing from a request reaches systemctl as a string.
type Server struct {
	removeSandbox func(string) error // private unprivileged cleanup seam
	// readStagedManifest is resolveBinaryJIT's manifest read; nil is
	// release.ReadStagedManifest. Tests count the reads (#405).
	readStagedManifest func(optDir, acct, ver, app string) (*release.Manifest, error)
	// jitGateHook, when set, runs as jitOwnerGate begins: tests pause a
	// start there to interleave another (#405 P1-1).
	jitGateHook func(host, unit string)
	// jitRemovalHook, when set, runs as soon as a jit drop-in removal has
	// been attempted (jitRemoved), before anything after it: tests suspend
	// a removal at the point where its reload debt must already be
	// published (#405, Astra branch review R3 P1-1).
	jitRemovalHook func(unit string)
	// hostClaims are the owner registrations of the starts and egress
	// restarts in flight, keyed by instance ID (provision.InstanceID; see
	// claimOwner), never by host name.
	hostClaimsMu sync.Mutex
	hostClaims   map[string]*hostClaim

	// Rechecked on bundle construction; starts retain these under the host fence.
	gvisorStaged                   sync.Map
	gvisorProbeNonce               string
	gvisorRemovals, gvisorReloaded uint64
	gvisorProbeMu                  sync.Mutex
	gvisorVerified                 execsandbox.RunscVerifier
	gvisorProbeIdentity            string
	sandboxBundleRoot              string
	sandboxRootfsRoot              string
	gvisorSweepBlocked             sync.Map
	gvisorIdentityTest             func() (string, error)
	gvisorBundleTestOps            *gvisorBundleOps
	gvisorProbeTestOps             *gvisorProbeOps

	SandboxConfigured  execsandbox.Configured
	SandboxEffective   execsandbox.Effective
	SandboxConfigErr   error
	SandboxReady       func(context.Context) error
	SandboxBaseline    func() error
	SandboxEnvironment func() error
	SandboxRunsc       func(context.Context) error
	HostClaims         bool

	// DemoBox is fixed from root-owned environment at service startup.
	DemoBox        bool
	DemoBuilder    demoBuilder
	HostDemo       func(string) (*registry.Route, error)
	DemoRunRoot    string
	DemoConfig     demo.Config
	DemoRoutes     func() ([]registry.Route, error)
	DemoPurgeGuard func(context.Context, func() error) error
	demoLocks      sync.Map
	snapshots      *demoSnapshotSupervisor

	ClaimStop http.Handler
	// ManagedAdmit is root's verified admission commit of a relayed ready
	// object (managedboot.CommitAdmission) and ManagedAdmission root's
	// current answer (managedboot.RootAdmission). While a managed box is
	// not admitted the workload start routes refuse (managedGate). nil
	// ManagedAdmission is a service with no managed door: every start
	// proceeds as on main, and POST /managed-admit is 404 without
	// ManagedAdmit.
	ManagedAdmit     func(wire []byte) error
	ManagedAdmission func() (managed, admitted bool, err error)
	// ManagedHold is root's commit of a relayed signed hold (managed
	// fleets 2c-lite, rule 21; production checks the required units'
	// admission drop-ins and reloads systemd first, managedHoldAt) and
	// ManagedHeld root's current hold (managedboot.RootHold). While held,
	// or on any doubt, the workload start routes refuse (managedGate).
	// ManagedRequired is the required unit set (the host's
	// managedHoldRequired, through RegistryView); nil refuses every hold.
	// POST /managed-hold is 404 without ManagedHold.
	ManagedHold     func(wire []byte) (holdID string, err error)
	ManagedHeld     func() (holdID string, held bool, err error)
	ManagedRequired func() ([]string, error)
	// ManagedHeldMarker is root's cheap held answer
	// (managedboot.RootHeldMarker: whether the held marker is there, no
	// fsync), on every GET ManagedAdmissionPath answer. nil answers not
	// held.
	ManagedHeldMarker func() (held bool, err error)
	// ClaimHeldRelease is the moves held-release route's handler (moves
	// Task 7b), registered only when set: the host sets it with both
	// CARLOS_HOST_CLAIM and CARLOS_MOVES_PHASE1 on, so with moves off the
	// route does not exist and main's 404 stands (whole-branch fixes,
	// item 6).
	ClaimHeldRelease http.Handler
	// Systemctl runs one systemctl invocation and returns its combined
	// output; production is exec.Command, tests record.
	Systemctl func(ctx context.Context, args ...string) (string, error)
	// PeerOK is asked once per accepted connection, before a byte is read.
	// Production requires SO_PEERCRED uid carlos and pid == MainPID of
	// carlos-edge.service (design §5.4). A refused connection is closed
	// with no response.
	PeerOK func(conn net.Conn) error
	// CgroupRoot is /sys/fs/cgroup; tests point it at a fixture tree.
	CgroupRoot string
	// ProbeOut is where the probe unit's StandardOutput=truncate: lands.
	ProbeOut string
	// FixtureOK verifies /etc/carlos/probe-secret is root:carlos 0640
	// and /dev/shm/carlos-probe is a root-owned file before a probe
	// verdict is accepted (design §8.5, codex R11-1, #126 R15).
	FixtureOK func() error
	// ProbeEvery is the re-run cadence (five minutes in production).
	ProbeEvery time.Duration
	Logf       func(string, ...any)

	// ExeRoot is where ensureExe lays out each instance's view of its own
	// build (#214 item 2); empty skips it, for tests of other verbs.
	ExeRoot string
	// OptDir is the version store's root (/opt/carlos), and HostApp reads a
	// host's account and app from the registry. Together they are what a
	// nested generation's staged executable is validated against
	// (validateStagedExe). Either one unset refuses every staged start.
	OptDir  string
	HostApp func(host string) (acct, app string, err error)
	// HostRuntime reads a host's runtime from the registry (Route.Runtime).
	// Only a row whose runtime is registry.RuntimeRootfsV1 is ever started
	// from an image; nil refuses every rootfs start (rootfs apps plan 2).
	HostRuntime func(host string) (string, error)
	// ProbeImage writes the rootfs probe's squashfs at dst (BuildProbeImage
	// in production), once per service start, at ProbeImageFile
	// (ProbeImagePath); nil skips the rootfs probe, which leaves the box
	// not rootfs-ready. RootfsProbeOut is where the rootfs probe unit's
	// output lands.
	ProbeImage     func(dst string) error
	ProbeImageFile string
	RootfsProbeOut string
	// DropInDir is where generation units' runtime drop-ins go
	// (/run/systemd/system). Empty refuses every generation start: the
	// template alone runs nothing (zero-downtime plan 2 D1).
	DropInDir string
	// ControlDir is where systemd keeps the drop-ins `systemctl
	// set-property --runtime` writes (process sizes, spec §6.6): "" is
	// RuntimeControlDir; tests point it at a fixture tree. Root only looks
	// there for a worker slice's directory (workerSliceResidue); it never
	// writes there, and nothing but `systemctl revert` removes from it.
	ControlDir string
	// ResolvConf is the box's resolv.conf and ResolvedConf resolved's
	// upstream list; whichever an instance sees (resolverFile) has its
	// nameservers re-opened through the egress fence before every probe
	// (#214 item 3).
	ResolvConf   string
	ResolvedConf string
	// LocalAddrs lists what routes to this box itself; a nameserver
	// inside it is never opened (#126). Production reads procfs
	// (localPrefixes); nil closes every resolver.
	LocalAddrs func() ([]netip.Prefix, error)
	// NFT runs nft for the edge fence (#990); nil never loads it and keeps
	// the full #367 deny (tests of other verbs, the hairpin reset server).
	NFT edgefence.Runner
	// EdgeFenceOff is host.env's CARLOS_EDGE_FENCE=off: the full deny,
	// whatever the box's addresses.
	EdgeFenceOff bool
	// Fleet is root's fleet-size gate (#892 S2): host.env's CARLOS_FLEET
	// (FleetEnv) and the box's MemTotal. Every tier, parent and live size
	// that only a fleet size makes valid passes it; the zero gate (a
	// shared box) takes small..xlarge and today's parents alone.
	Fleet cgroup.FleetGate
	// DenyEvery is denyLoop's cadence: how often the box's addresses are
	// re-read for a change, so a new one is denied to every nested unit
	// (#367; 10 s in production). Zero runs no loop.
	DenyEvery time.Duration
	// DataRoot is the instance data tree, and Statfs reports its free and
	// total bytes; a nil Statfs skips the disk floors (#214 item 1).
	DataRoot  string
	Statfs    func(path string) (avail, total uint64, err error)
	DiskEvery time.Duration

	// cmdPollEvery, cmdWaitBound and cmdStartBound pace the one-shot
	// routes (/cmd and /tty): how often GET /cmd/{host} re-reads the unit
	// (250 ms), how long it holds a request (30 s, run spec §5.4), and how
	// long POST /cmd waits for the queued start to show a new invocation
	// (10 s). Zero is the default; tests shorten them.
	cmdPollEvery, cmdWaitBound, cmdStartBound time.Duration
	// cmdLocks holds one *sync.Mutex per one-shot role and host
	// (oneShotKey, PF-7), taken by a start from its ActiveState read to its
	// answer, so two starts of one role for one host cannot both pass the
	// check, and a session's start never waits behind a command's.
	cmdLocks sync.Map
	// sliceLocks holds one *sync.Mutex per host slice, keyed by
	// SliceName: /size and /parent, the two verbs that write a running
	// slice's properties, take it (lockSliceWrites), so neither runs, nor
	// is read back, in the middle of the other (#329).
	sliceLocks sync.Map

	// Run executes one command as root and returns its combined output;
	// production is exec.CommandContext, tests record. Only
	// inspectMountpoints uses it, and every argument it passes is a
	// constant: nothing from a request reaches it.
	Run func(ctx context.Context, args ...string) (string, error)
	// Journal runs journalctl with args and returns its combined output;
	// production is internal/systemd's bounded journalctl Command, tests
	// record. nil skips the journal tail a failed gVisor probe logs.
	Journal func(ctx context.Context, args ...string) (string, error)

	// Build is the build this process runs (version.Build), answered on
	// every /ready as the BuildHeader so the agent can see it talks to
	// its own release (#256). Empty sends no header, which a client of
	// this release reads as an older service.
	Build string
	// ExeCurrent reports whether this process still runs the installed
	// platform binary; nil skips the check. Production compares
	// /proc/self/exe with /opt/carlos/carlos by identity
	// (installedBinaryCurrent). Asked on every /ready, not once at probe
	// time, because the binary can change at any moment after the probe
	// ran: that is exactly the stale-service case of #256.
	ExeCurrent func() error

	// Egress asserts the host slice's egress allow on every start path,
	// after the tier step (or its skip) and before systemctl start (#328);
	// an assert error refuses the start. Nil is off.
	Egress *EgressAsserter

	// cgroupWaitBudget bounds a wait for an empty cgroup; tests shorten it.
	cgroupWaitBudget time.Duration
	// seedCleanupBudget bounds each of handleSeed's detached stretches
	// (the reads, checks and cleanup around its submissions); 0 is 30s.
	// Tests shorten it.
	seedCleanupBudget time.Duration

	// genMu guards genStarting, the BINARY generation units a start is
	// preparing now. The leftover sweep never removes the files of one of
	// them. A rootfs unit has its own lock instead (rootfsUnitLocks).
	genMu sync.Mutex
	// genStarting counts the binary generation starts of each unit in
	// flight.
	genStarting map[string]int
	// starts is every start request being served now, for the sweep
	// (startsinflight.go).
	starts startsInFlight
	// rootfsLocks holds one lock entry per rootfs unit name being started
	// or removed right now (rootfs_unitlock.go, task 11 fix E6): a start
	// holds it from its layout through systemctl start and its own
	// cleanup; a removal holds it from the proof through the raw removal,
	// or refuses when it is taken. An entry goes with its last holder or
	// waiter. rootfsLocksMu guards the map and the entries' reference
	// counts.
	rootfsLocksMu sync.Mutex
	rootfsLocks   map[string]*rootfsUnitLock
	// rootfsProvenHook, if set, runs between a rootfs unit's termination
	// proof and its raw removal, with the unit's name: tests interleave a
	// start there.
	rootfsProvenHook func(unit string)

	// Legacy run start attempts per host (legacystart.go, #292): the
	// starts in flight, the stops in progress, and each host's barrier,
	// the accept order of the latest stop's request. connSeq numbers
	// connections in accept order.
	legacyMu       sync.Mutex
	legacyStarts   map[string]map[*legacyAttempt]struct{}
	legacyStopping map[string]int
	legacyBarrier  map[string]uint64
	connSeq        atomic.Uint64
	// legacyJoin overrides legacyJoinBudget; tests shorten it.
	legacyJoin time.Duration

	mu     sync.Mutex
	report ProbeReport
	probed bool
	// lastDeny is the box-address deny denyLocalAddrs last applied, sorted
	// and deduplicated (denySet); denyLoop compares a fresh read with it.
	lastDeny      []netip.Prefix
	hairpinActive bool
	hairpinWatch  groupHairpinWatch
	// fenceAddrs is what the deny denyLocalAddrs last applied exempts for
	// the edge fence (#990, edgefence.go), sorted; empty when the deny is
	// whole. fenceReason says why it is whole. denyApplied is whether any
	// deny has been applied since this service started (guardStarts
	// refuses starts until one has).
	fenceAddrs  []netip.Addr
	fenceReason string
	fenceRetry  bool
	denyApplied bool
	// denyMu runs one denyLocalAddrs at a time (RunProbe's and denyLoop's),
	// so an older read of the addresses is never applied over a newer one.
	denyMu sync.Mutex
	// startLines is inspectMountpoints' verdict, taken once at start and
	// folded into every report RunProbe stores. A failing line keeps the
	// box not ready whatever the probe says, until an operator clears the
	// files and restarts the service.
	startLines []VerdictLine
	// The rootfs probe's verdict (rootfs apps plan 2), beside the binary
	// one; ReadyRootfs needs both.
	rootfsReport ProbeReport
	rootfsProbed bool
	// rootfsProbeMu serialises rootfs probe runs, which share one exe
	// layout and one output file; probeImageBuilt, under it, is whether
	// this service has built the probe image yet.
	rootfsProbeMu   sync.Mutex
	probeImageBuilt bool
	// The jit drop-in's owed-reload state (R11, rootfs.go): jitRemovals
	// counts removals that deleted a file and post-start mismatches,
	// jitReloadedThrough is the count a successful daemon-reload began
	// after, and jitReloadedOnce is false until this service's first
	// successful reload, because a restarted service cannot know what
	// systemd has loaded. jitRemovalsPending counts the removals in
	// progress (beginJITRemoval): each owes a reload from before its file
	// goes until its outcome is recorded.
	jitRemovals, jitReloadedThrough uint64
	jitReloadedOnce                 bool
	jitRemovalsPending              int

	// imageDigests caches validateStagedImage's hashes by file identity.
	imageDigests imageDigests

	// StartMarks is the start marks directory (StartMarksDir; startmarks.go,
	// #1981): every start verb marks the instance units it names there
	// first. Empty marks nothing.
	StartMarks string
}

const (
	probeUnit    = "carlos-instance-probe.service"
	edgeUnit     = "carlos-edge.service"
	parentSlices = "carlos.slice/carlos-instances.slice"
)

// Run is `carlos instance-control`.
func Run(args []string) {
	runWithClaim(args, nil, nil, RegistryView{}, nil, SandboxSettingsFromEnvironment(os.Getenv))
}

// RunWithRegistry is RunWithRegistryView with the account-and-app read only:
// such a service refuses every rootfs start. egress is as for
// RunWithRegistryView.
func RunWithRegistry(args []string, hostApp func(string) (string, string, error), egress *EgressAsserter) {
	RunWithRegistryView(args, RegistryView{HostApp: hostApp}, egress, SandboxSettingsFromEnvironment(os.Getenv))
}

// RunWithRegistryView serves with view as the service's reads of the
// registry, and with the egress asserter (#328): the start paths and POST
// /egress assert through it, and its Loop re-asserts every populated host
// slice every 30 s. A nil egress is off.
func RunWithRegistryView(args []string, view RegistryView, egress *EgressAsserter, sandbox SandboxSettings) {
	runWithClaim(args, nil, nil, view, egress, sandbox)
}

func runWithClaim(args []string, claim, heldRelease http.Handler, view RegistryView, egress *EgressAsserter, sandbox SandboxSettings) {
	fs := flag.NewFlagSet("instance-control", flag.ExitOnError)
	fs.Usage = cliflag.Usage(fs, "usage: carlos instance-control (socket-activated by carlos-instance-control.socket)")
	_ = fs.Parse(args)
	if os.Geteuid() != 0 {
		log.Fatal("instance-control: this is the root service behind carlos-instance-control.socket; it is not for operators")
	}
	settings := sandbox
	cfg, claims, cfgErr := ControlConfig(os.Getenv, settings)
	if cfgErr != nil {
		log.Fatal("instance-control: demo box configuration refused")
	}
	if cfg.BoxMode() && claim == nil {
		egress = nil
	}
	s := &Server{
		SandboxConfigured: settings.Configured, SandboxEffective: settings.Effective, SandboxConfigErr: settings.Err,
		SandboxBaseline: settings.Baseline, SandboxRunsc: settings.Runsc, SandboxEnvironment: settings.Environment,
		DemoBox:          cfg.BoxMode(),
		HostClaims:       claims,
		ClaimStop:        claim,
		ClaimHeldRelease: heldRelease,
		Systemctl: func(ctx context.Context, args ...string) (string, error) {
			out, err := systemd.Command(systemd.Systemctl, args...).CombinedOutput(ctx)
			return string(out), err
		},
		Journal: func(ctx context.Context, args ...string) (string, error) {
			out, err := systemd.Command(systemd.Journalctl, args...).CombinedOutput(ctx)
			return string(out), err
		},
		Run: func(ctx context.Context, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
			return string(out), err
		},
		PeerOK: productionPeerOK(),
		// Root's admission authority on a managed box (2b-2): every
		// production service carries it, claims on or off; on a BYO box
		// RootAdmission answers admitted and nothing changes.
		ManagedAdmit:      func(wire []byte) error { return managedboot.CommitAdmission("/", wire) },
		ManagedAdmission:  func() (bool, bool, error) { return managedboot.RootAdmission("/") },
		CgroupRoot:        "/sys/fs/cgroup",
		ProbeOut:          filepath.Join(controlsock.Dir, "probe.out"),
		FixtureOK:         ProbeFixturesOK,
		ProbeEvery:        5 * time.Minute,
		Logf:              log.Printf,
		ExeRoot:           filepath.Join(controlsock.Dir, "exe"),
		OptDir:            "/opt/carlos",
		HostApp:           view.HostApp,
		HostRuntime:       view.HostRuntime,
		HostDemo:          view.HostDemo,
		DemoConfig:        cfg,
		DemoRoutes:        view.DemoRoutes,
		DemoPurgeGuard:    view.DemoPurgeGuard,
		DemoRunRoot:       "/run/carlos/instances",
		sandboxBundleRoot: "/run/carlos-control/oci",
		sandboxRootfsRoot: "/var/lib/carlos/oci-rootfs",
		ProbeImage:        BuildProbeImage,
		ProbeImageFile:    ProbeImagePath,
		RootfsProbeOut:    filepath.Join(controlsock.Dir, "rootfs-probe.out"),
		DropInDir:         "/run/systemd/system",
		ResolvConf:        "/etc/resolv.conf",
		ResolvedConf:      ResolvedConf,
		LocalAddrs:        func() ([]netip.Prefix, error) { return localPrefixes(fibTriePath, ifInet6Path) },
		NFT:               edgefence.Exec,
		EdgeFenceOff:      os.Getenv(EdgeFenceEnv) == "off",
		Fleet:             productionFleetGate(os.Getenv),
		DenyEvery:         10 * time.Second,
		DataRoot:          "/data/instances",
		Statfs:            statfsBytes,
		DiskEvery:         30 * time.Second,
		Build:             version.Build,
		ExeCurrent:        installedBinaryCurrent,
		Egress:            egress,
		StartMarks:        StartMarksDir,
	}
	// #990: every start this service asks for checks the edge fence first
	// (guardStarts, edgefence.go); #1981: and marks its instance units.
	s.Systemctl = s.guardStarts(s.Systemctl)
	// Root's hold authority on a managed box (2c-lite, rule 21), claims on
	// or off like admission; on a BYO box RootHold answers not held.
	s.ManagedRequired = view.ManagedRequired
	s.ManagedHold = s.ProductionManagedHold()
	s.ManagedHeld = func() (string, bool, error) { return managedboot.RootHold("/") }
	s.ManagedHeldMarker = func() (bool, error) { return managedboot.RootHeldMarker("/") }
	s.bindSandboxEgress()
	s.bindEgressFence()
	ln, activated, err := activatedListener()
	if err != nil {
		log.Fatalf("instance-control: %v", err)
	}
	if !activated {
		// Not socket-activated (a hand run): bind the path ourselves with
		// the same ownership the socket unit gives it.
		ln, err = bindControlSocket(controlsock.Path)
		if err != nil {
			log.Fatalf("instance-control: %v", err)
		}
	}
	// #1981: before the first request, so a start of the edge from now on
	// leaves bound units down until this service starts them.
	if err := EnsureStartMarks(s.StartMarks); err != nil {
		log.Printf("instance-control: %v (an edge restart brings every instance back, for the agent to stop)", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.resumeGroupHairpin(ctx); err != nil {
		log.Fatal(err)
	}
	// #990: the deny is a runtime drop-in that outlives this process, and
	// may exempt an address whose fence an nft flush removed while it was
	// down. Check the fence, or put the whole deny back, before serving.
	// On a failure starts are refused (guardStarts) until a deny applies.
	if err := s.denyLocalAddrs(ctx); err != nil {
		log.Printf("instance-control: box-address deny at start: %v", err)
	}
	s.InspectMountpoints(ctx)
	firstProbe := make(chan struct{})
	builderEnv := os.Getenv
	if settings.Err != nil {
		builderEnv = func(k string) string {
			if k == "CARLOS_DEMO_BUILD_WORKER" {
				return ""
			}
			return os.Getenv(k)
		}
	}
	builder, err := demobuild.NewWorker(builderEnv, func(ctx context.Context) error {
		select {
		case <-firstProbe:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := s.sandboxAdmission(ctx); err != nil {
			return err
		}
		if _, ready := s.Ready(); !ready {
			return demobuild.ErrBuild
		}
		return nil
	}, func() (execsandbox.Family, error) { return s.unitFamily(s.effectiveSandbox(), roleBuild, nil) })
	if err != nil {
		log.Fatalf("instance-control: demo builder: %v", err)
	}
	defer builder.Close()
	if builder != nil {
		s.DemoBuilder = builder
	}
	if s.DemoBox {
		s.snapshots = newDemoSnapshotSupervisor(s)
	}
	go s.probeLoop(ctx, firstProbe)
	go s.diskLoop(ctx)
	go s.Egress.Loop(ctx, s.DiskEvery)
	if err := s.Serve(ctx, ln); err != nil {
		log.Fatalf("instance-control: %v", err)
	}
}

// Serve accepts connections, asks PeerOK about each, and hands the accepted
// ones to the HTTP server one at a time through a listener that only ever
// yields vetted connections.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.snapshots != nil {
		s.snapshots.ensureReady(ctx)
	}
	if s.DemoBuilder != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				if err := s.initializeDemoBuilder(ctx); err == nil {
					return
				} else {
					s.logf("instance-control: demo builder: %v", err)
				}
				timer := time.NewTimer(5 * time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()
		defer func() { cancel(); <-done }()
	}
	vetted := &vettedListener{Listener: ln, ok: s.peerOK, logf: s.logf}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ConnContext: s.connContext}
	// One request per connection (#292): a connection's accept order is the
	// request's (connContext), which the legacy start fence relies on, so a
	// client may not reuse one. The agent's client never does.
	srv.SetKeepAlivesEnabled(false)
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	err := srv.Serve(vetted)
	if errors.Is(err, http.ErrServerClosed) || ctx.Err() != nil {
		return nil
	}
	return err
}

// vettedListener runs the peer check inside Accept so a refused peer is
// closed before net/http ever reads from it.
type vettedListener struct {
	net.Listener
	ok   func(net.Conn) error
	logf func(string, ...any)

	// lastLog and suppressed rate-limit the refusal log to at most one
	// line per second: a refusing peer that reconnects in a tight loop
	// (the common shape while carlos-edge.service has no MainPID yet)
	// would otherwise flood the log at the same rate. Accept is only ever
	// called from the one goroutine net/http.Server.Serve runs its accept
	// loop on, so these need no lock of their own.
	lastLog    time.Time
	suppressed int
}

func (v *vettedListener) Accept() (net.Conn, error) {
	for {
		c, err := v.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := v.ok(c); err != nil {
			v.logRefusal(err)
			c.Close()
			continue
		}
		return c, nil
	}
}

func (v *vettedListener) logRefusal(err error) {
	now := time.Now()
	if !v.lastLog.IsZero() && now.Sub(v.lastLog) < time.Second {
		v.suppressed++
		return
	}
	if v.suppressed > 0 {
		v.logf("instance-control: refused connection: %v (%d more refusals suppressed)", err, v.suppressed)
	} else {
		v.logf("instance-control: refused connection: %v", err)
	}
	v.lastLog = now
	v.suppressed = 0
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// peerOK calls through s.PeerOK per connection (never captured into a
// closure at Serve start) so a caller that sets PeerOK after Serve has
// begun — a test, or a production reconfiguration — takes effect on the
// very next Accept instead of being silently ignored (codex review,
// fix round 2 item 1).
func (s *Server) peerOK(c net.Conn) error { return s.PeerOK(c) }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.DemoBox {
		mux.HandleFunc("POST /demo-freeze", s.handleDemoFreeze)
		mux.HandleFunc("POST /demo-snapshot", s.handleDemoSnapshot)
		mux.HandleFunc("POST /demo-snapshot/close", s.handleDemoSnapshotClose)
		mux.HandleFunc("POST /demo-purge", s.handleDemoPurge)
		mux.HandleFunc("POST /demo-build", s.handleDemoBuild)
		mux.HandleFunc("GET /demo-build/ready", s.handleDemoBuildReady)
	}
	if s.ClaimStop != nil {
		mux.Handle("POST /claim/stop", s.ClaimStop)
		mux.Handle("POST /claim/retire", s.ClaimStop)
		mux.Handle("POST /claim/handover", s.ClaimStop)
		mux.Handle("POST /claim/recovery-rebind", s.ClaimStop)
		mux.Handle("POST /claim/journal", s.ClaimStop)
		mux.Handle("POST /claim/execution", s.ClaimStop)
		mux.Handle("POST /claim/writers-stopped", s.ClaimStop)
		mux.Handle("POST /claim/launch", s.ClaimStop)
	}
	if s.ClaimHeldRelease != nil {
		// moves Task 7b: the held release under the claim, only with both
		// flags on (item 6); off, the route is absent as on main.
		mux.Handle("POST /claim/held-release", s.ClaimHeldRelease)
	}
	if groupHairpinMarker() {
		mux.HandleFunc("POST /group-hairpin", s.handleHairpin)
	}
	mux.HandleFunc("POST "+mintBarrierPath, s.claimAwareLegacy(s.handleMintBarrier))
	mux.HandleFunc("POST /start", s.claimAwareLegacy(s.trackStart(s.handleStart)))
	mux.HandleFunc("POST /seed", s.claimAwareLegacy(s.trackStart(s.handleSeed)))
	mux.HandleFunc("POST /stop", s.claimAwareLegacy(s.handleStop))
	mux.HandleFunc("POST /reset", s.claimAwareLegacy(s.handleReset))
	mux.HandleFunc("POST /sweep", s.claimAwareLegacy(s.handleSweep))
	mux.HandleFunc("POST /parent", s.claimAwareLegacy(s.handleParent))
	mux.HandleFunc("POST /cmd", s.claimAwareLegacy(s.trackStart(s.handleOneShot(RoleCmd))))
	mux.HandleFunc("GET /cmd/{host}", s.claimAwareLegacy(s.handleOneShotStatus(RoleCmd)))
	// An interactive session (rootfs apps design §5.10): /cmd's behaviour
	// exactly, on the tty role's unit, exe sources and lock.
	mux.HandleFunc("POST /tty", s.claimAwareLegacy(s.trackStart(s.handleOneShot(RoleTTY))))
	mux.HandleFunc("GET /tty/{host}", s.claimAwareLegacy(s.handleOneShotStatus(RoleTTY)))
	// A live size is a legacy verb: with host claims on there is no live
	// change, and a new size waits for the next start (#329, spec §5.4).
	mux.HandleFunc("POST /size", s.claimAwareLegacy(s.handleSize))
	mux.HandleFunc("GET /size", s.claimAwareLegacy(s.handleSizeReadBack))
	mux.HandleFunc("GET /ready", s.handleReady)
	// Egress is root's own state, not a legacy unit verb: served with
	// host claims on too, where the asserter writes no allow (ruling 9).
	mux.HandleFunc("POST /egress", s.handleEgress)
	mux.HandleFunc("GET /egress", s.handleEgressStatus)
	mux.HandleFunc("GET "+RootfsReadyPath, s.handleReadyRootfs)
	mux.HandleFunc("POST "+ManagedAdmitPath, s.handleManagedAdmit)
	mux.HandleFunc("GET "+ManagedAdmissionPath, s.handleManagedAdmission)
	mux.HandleFunc("POST "+ManagedHoldPath, s.handleManagedHold)
	return s.managedGate(s.sandboxHandler(s.demoHandler(mux)))
}

// handleEgress re-asserts one host's slice now (the agent's nudge after
// its registry column changed). The request carries only a host; every
// address written comes from the egress source.
func (s *Server) handleEgress(w http.ResponseWriter, r *http.Request) {
	req, err := parseRequest(r, verbShape{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.Egress.Assert(r.Context(), req.host); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleEgressStatus answers every host's last egress report.
func (s *Server) handleEgressStatus(w http.ResponseWriter, _ *http.Request) {
	st := EgressStatus{Hosts: s.Egress.Reports()}
	if st.Hosts == nil {
		st.Hosts = map[string]EgressReport{}
	}
	writeJSON(w, http.StatusOK, st)
}

// request is the validated form of a verb's query: nothing else reaches a
// unit name.
type request struct {
	host string
	role Role
	tier cgroup.Limit
	// workerTier is a capped worker's own size (process sizes, spec §6.3):
	// /start's worker_memory_max, a fleet size. Zero is the shared shape: the
	// worker runs in the copy's slice, under the copy's tier, as before.
	workerTier cgroup.Limit
	gen        uint64 // a generation of the run role (zero-downtime spec §7.6); 0 is none
	kill       bool
	exe        StagedExe // a staged build to mount (zero-downtime plan 3); Path "" is none
	// runtime is "rootfs" when the verb is about a rootfs unit (rootfs apps
	// plan 2), "" otherwise; image is the staged image a rootfs launch
	// names, and worker the worker name a RoleWorker request carries.
	runtime string
	worker  string
	image   StagedImage
}

// rootfs reports whether the request is about a rootfs unit.
func (req request) rootfs() bool { return req.runtime == runtimeRootfs }

// runtimeRootfs is the one value the runtime query field takes.
const runtimeRootfs = "rootfs"

// verbShape is what a verb's query may carry.
type verbShape struct {
	roles []Role
	tier  bool
	gen   bool
	kill  bool
	exe   bool // a start, seed or cmd verb: the staged build its unit binds
	// seed is the /seed verb, which names no role: its unit is the seed
	// unit, which may bind a staged build (settings spec §4.2).
	seed bool
	// cmd is /cmd or /tty, whose staged build is the serving generation's, as the
	// legacy sidecar's is (run spec §5.4 under zero-downtime spec §7.5).
	cmd bool
	// rootfs is a launch verb (/start, /cmd, /tty): runtime=rootfs and the image
	// fields come together or not at all. rootfsStop is a termination verb
	// or the status poll (/stop, /reset, GET /cmd/{host}, GET /tty/{host}): runtime=rootfs
	// alone, and any image field is a 400 (Astra R1 finding 6). worker
	// admits worker=<name> beside role=worker.
	rootfs     bool
	rootfsStop bool
	worker     bool
}

// maxCmdBody bounds the JSON body of a rootfs /cmd ({"argv": [...]}).
const maxCmdBody = 64 << 10

func parseRequest(r *http.Request, v verbShape) (request, error) {
	q := r.URL.Query()
	host := q.Get("host")
	if !provision.ValidHostShape(host) {
		return request{}, fmt.Errorf("host %q is not a host", host)
	}
	req, err := parseQuery(host, q, v)
	if err != nil {
		return request{}, err
	}
	if v.cmd && req.rootfs() && r.Body != nil {
		// An operator's argv rides in the body, bounded; the query names
		// the process instead, never both (Astra R1 finding 7).
		raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxCmdBody))
		if err != nil {
			return request{}, fmt.Errorf("cmd body: %v", err)
		}
		if len(raw) > 0 {
			var body struct {
				Argv []string `json:"argv"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				return request{}, fmt.Errorf("cmd body: %v", err)
			}
			req.image.Argv = body.Argv
		}
		if (req.image.Process == "") == (len(req.image.Argv) == 0) {
			return request{}, errors.New("a rootfs cmd names a process or carries an argv, one of the two")
		}
		for _, w := range req.image.Argv {
			if w == "" || strings.ContainsRune(w, 0) {
				return request{}, errors.New("argv holds an empty word or a NUL byte")
			}
		}
	}
	return req, nil
}

// parseQuery is parseRequest over the query alone, for a verb whose host
// is in its path (GET /cmd/{host}, GET /tty/{host}).
func parseQuery(host string, q url.Values, v verbShape) (request, error) {
	req := request{host: host}
	// role=worker is a rootfs role only (preflight 1.1): without
	// runtime=rootfs it is refused on every verb before any handler runs, or
	// POST /stop?role=worker would name the host's binary run unit.
	if (q.Get("role") == string(RoleWorker) || q.Has("worker")) && q.Get("runtime") != runtimeRootfs {
		return request{}, errors.New("role worker is a rootfs role: it needs runtime=rootfs")
	}
	if q.Has("runtime") {
		if q.Get("runtime") != runtimeRootfs {
			return request{}, fmt.Errorf("runtime %q is not rootfs", q.Get("runtime"))
		}
		if !v.rootfs && !v.rootfsStop {
			return request{}, errors.New("this verb takes no runtime")
		}
		req.runtime = runtimeRootfs
	}
	if len(v.roles) > 0 {
		role, ok := ParseRole(q.Get("role"))
		if !ok {
			return request{}, fmt.Errorf("role %q is not run, seed, sidecar, cmd or worker", q.Get("role"))
		}
		allowed := false
		for _, r := range v.roles {
			allowed = allowed || r == role
		}
		if !allowed {
			return request{}, fmt.Errorf("role %s is not valid for this verb", role)
		}
		req.role = role
	}
	if q.Has("worker") {
		name := q.Get("worker")
		if !v.worker || req.role != RoleWorker {
			return request{}, errors.New("worker=<name> belongs to role=worker on a rootfs verb")
		}
		if !release.ValidWorkerName(name) {
			return request{}, fmt.Errorf("worker %q is not a worker name", name)
		}
		req.worker = name
	}
	if req.role == RoleWorker && req.worker == "" {
		return request{}, errors.New("role worker needs worker=<name>")
	}
	if q.Has("image") || q.Has("process") {
		if !v.rootfs {
			return request{}, errors.New("this verb takes no image, version, digest or process")
		}
		if !req.rootfs() {
			return request{}, errors.New("an image needs runtime=rootfs")
		}
	}
	if req.rootfs() && v.rootfsStop && (q.Has("version") || q.Has("digest")) {
		return request{}, errors.New("this verb takes no image, version, digest or process")
	}
	if req.rootfs() && v.rootfs {
		if !q.Has("image") || q.Get("image") == "" {
			return request{}, errors.New("runtime=rootfs needs an image, its version and its digest")
		}
		if q.Has("exe") {
			return request{}, errors.New("a rootfs launch names an image, never an exe")
		}
		if !release.ValidVersion(q.Get("version")) {
			return request{}, fmt.Errorf("version %q is not a version", q.Get("version"))
		}
		req.image = StagedImage{Path: q.Get("image"), Version: q.Get("version"), Digest: q.Get("digest"), Process: q.Get("process")}
	}
	if v.tier {
		n, err := strconv.ParseInt(q.Get("memory_max"), 10, 64)
		if err != nil {
			return request{}, fmt.Errorf("memory_max %q is not a number", q.Get("memory_max"))
		}
		// Any row here; a fleet row is the fleet gate's to judge
		// (parseTierRequest, setTier).
		if _, ok := cgroup.SizeOf(cgroup.Limit{MemoryMax: n}); !ok {
			return request{}, fmt.Errorf("memory_max %d is not a platform tier", n)
		}
		req.tier = cgroup.Limit{MemoryMax: n}
	}
	if q.Has("worker_memory_max") {
		// A capped worker's size (process sizes, spec §6.3): a rootfs worker
		// start only, and a fleet size only. Whether this box can run it is
		// the fleet gate's to judge (parseTierRequest), as for memory_max.
		if !v.worker || !v.tier || req.role != RoleWorker || !req.rootfs() {
			return request{}, errors.New("worker_memory_max is only valid for a rootfs worker start") // PZ-R7
		}
		raw := q.Get("worker_memory_max")
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return request{}, fmt.Errorf("worker_memory_max %q is not a number", raw) // PZ-R8
		}
		size, ok := cgroup.SizeOf(cgroup.Limit{MemoryMax: n})
		if !ok || !cgroup.FleetSize(size.Name) {
			return request{}, fmt.Errorf("worker_memory_max %d is not a fleet size this box knows", n) // PZ-R9
		}
		req.workerTier = size.Limit
	}
	if q.Has("gen") {
		raw := q.Get("gen")
		if !v.gen {
			return request{}, errors.New("this verb takes no generation")
		}
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
			return request{}, fmt.Errorf("gen %q is not a generation", raw)
		}
		if req.role != RoleRun {
			return request{}, fmt.Errorf("role %s has no generations", req.role)
		}
		req.gen = n
	}
	if q.Has("kill") {
		// A generation's stop, or (rootfs apps Plan 6 Task 7a, Call A1) a
		// rootfs one-shot unit's: the agent's kill of a run or a session at
		// its lease's loss. No other stop takes it.
		oneShot := req.rootfs() && v.rootfsStop && OneShot(req.role)
		if !v.kill || (req.gen == 0 && !oneShot) || q.Get("kill") != "1" {
			return request{}, errors.New("kill=1 belongs to a generation stop only")
		}
		req.kill = true
	}
	// A rootfs launch's version and digest are its image's (above); every
	// other verb's are a staged executable's.
	if q.Has("exe") || (!req.rootfs() && (q.Has("version") || q.Has("digest"))) {
		if !v.exe {
			return request{}, errors.New("this verb takes no staged executable")
		}
		if x := q.Get("exe"); x != "" {
			// A generation start; the legacy sidecar (zero-downtime spec
			// §7.5: it runs its instance's serving artifact); a run's
			// command, which runs that same artifact; or the original
			// template's run unit and the seed unit, which run the build a
			// cold wake recorded (settings spec §4.2). Every one is
			// validated before anything is laid out (refuseStagedExe).
			if req.gen == 0 && !v.seed && !v.cmd && req.role != RoleRun && req.role != RoleSidecar {
				return request{}, errors.New("exe is only for a run, seed or sidecar unit, a run's command, or a generation start")
			}
			req.exe = StagedExe{Path: x, Version: q.Get("version"), Digest: q.Get("digest")}
		} else {
			return request{}, errors.New("version and digest need an exe")
		}
	}
	return req, nil
}

// setTier writes the whole tier onto the host slice in one call: the
// memory caps, and the CPU and IO shares that follow from the same tier
// (#214 item 1). Seed, instance and sidecar share all of it.
func (s *Server) setTier(ctx context.Context, host string, tier cgroup.Limit) error {
	if s.DemoBox {
		small, _ := cgroup.SizeByName("small")
		tier = small.Limit
	}
	if err := s.tierAllowed(tier); err != nil {
		return err
	}
	family := execsandbox.FamilySystemd
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		family = execsandbox.FamilyGVisor
	}
	return sliceTierFor(ctx, s.Systemctl, host, tier, family)
}

// lockSliceWrites takes host's slice lock and returns its unlock. It is
// held for one host at a time and never across a unit start or a wait:
// /size holds it across its write and read-back, /parent across its one
// set-property. Nothing takes cmdLocks, legacyMu, genMu or the egress
// asserter's lock while holding it.
func (s *Server) lockSliceWrites(host string) func() {
	m, _ := s.sliceLocks.LoadOrStore(SliceName(host), new(sync.Mutex))
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// sliceTier is setTier's one systemctl call, shared with the claim launch.
func sliceTier(ctx context.Context, systemctl func(context.Context, ...string) (string, error), host string, tier cgroup.Limit) error {
	return sliceTierFor(ctx, systemctl, host, tier, execsandbox.FamilySystemd)
}
func sliceTierFor(ctx context.Context, systemctl func(context.Context, ...string) (string, error), host string, logical cgroup.Limit, family execsandbox.Family) error {
	_, err := systemctl(ctx, sliceTierArgs(SliceName(host), logical, family)...)
	return err
}

// sliceTierArgs is the one set-property call that gives slice a tier: its
// memory caps and the CPU and IO shares that follow from the same size.
// The copy's slice (sliceTierFor) and a capped worker's
// (applyWorkerSliceProperties) both take their rows from it, so the two
// cannot drift (process sizes, spec §6.4).
func sliceTierArgs(slice string, logical cgroup.Limit, family execsandbox.Family) []string {
	tier := logical
	if family == execsandbox.FamilyGVisor {
		tier = execsandbox.Physical(logical)
	}
	max := strconv.FormatInt(tier.MemoryMax, 10)
	sh := cgroup.SharesOf(logical)
	args := []string{"set-property", "--runtime", slice, "MemoryMax=" + max, "MemoryHigh=" + strconv.FormatInt(cgroup.HighOf(tier.MemoryMax), 10), "MemorySwapMax=" + max, "CPUWeight=" + strconv.Itoa(sh.CPUWeight), "CPUQuota=" + strconv.Itoa(sh.CPUQuotaPercent) + "%", "IOWeight=" + strconv.Itoa(sh.IOWeight)}
	if family == execsandbox.FamilyGVisor {
		args = append(args, "TasksMax=320")
	}
	return args
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// startVerb is what /start's query may carry.
var startVerb = verbShape{roles: []Role{RoleRun, RoleSidecar, RoleWorker}, tier: true, gen: true, exe: true, rootfs: true, worker: true}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, err := s.parseTierRequest(r, startVerb)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if req.role == RoleRun && req.gen == 0 && !req.rootfs() {
		// An attempt a /stop of this host can cancel and join, and that a
		// stop which has already run refuses (legacystart.go, #292).
		attempt, finish, err := s.beginLegacyStart(ctx, req.host, requestSeq(ctx))
		if err != nil {
			http.Error(w, "start: "+err.Error(), http.StatusConflict)
			return
		}
		defer finish()
		ctx = attempt
	}
	role := req.role
	if req.gen != 0 {
		role = roleGen
	}
	family, err := s.requestFamily(req, role)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}

	if s.DemoBox {
		if req.rootfs() || req.role != RoleRun {
			http.Error(w, demo.ErrPolicy.Error(), http.StatusForbidden)
			return
		}
		small, _ := cgroup.SizeByName("small")
		req.tier = small.Limit
	}
	if req.rootfs() {
		s.startRootfs(w, r, req)
		return
	}
	unit := UnitName(req.role, req.host)
	switch {
	case req.gen != 0:
		unit = GenUnitName(req.host, req.gen)
	case family == execsandbox.FamilyGVisor:
		unit = GVisorUnitName(req.host)
	}
	// The host's owner, read once for this start and registered until it
	// returns: its staged-exe check, its jit decision and its drop-in's
	// stamp all use it (#405 decision 2), and a different owner's start or
	// egress restart meanwhile is refused (P1-1 ruling).
	owner, ownerErr, release, err := s.claimHostOwner(req.host)
	if err != nil {
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusConflict)
		return
	}
	defer release()
	// A generation naming the serving build, a sidecar naming its
	// generation's staged build, or a run unit naming the build its cold
	// wake recorded, is validated against that owner (validateStagedExeFor:
	// the owner's own VersionPath, the attempt's digest) before root reads
	// any manifest the request's version selects, and before anything is
	// laid out (Astra branch review R3 P2-7). Only then is jit decided, from
	// that validated build alone (rule 6). A demo box refuses a jit release
	// here, before the generation dispatch and before any gVisor
	// preparation (decision 7).
	exeAt := time.Now()
	if s.refuseStagedExe(w, req, unit, owner, ownerErr) {
		return
	}
	exeCheck := time.Since(exeAt)
	version, jit := s.resolveBinaryJIT(owner, req.host, req.exe)
	if s.refuseJIT(w, req.host, unit, jit) {
		return
	}
	if req.gen != 0 {
		s.startGen(w, r, req, owner, version, jit, exeCheck)
		return
	}
	if unit == "" {
		// Only a worker has no binary unit, and parseRequest refused it
		// above; this stands so no later role can reach systemctl as "".
		http.Error(w, "role "+string(req.role)+" has no binary unit", http.StatusBadRequest)
		return
	}
	if family == execsandbox.FamilyGVisor {
		if err := s.gvisorReady(ctx); err != nil {
			http.Error(w, err.Error(), 503)
			return
		}
		if err := s.assertGVisorIdle(ctx, req.host); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		if err := s.finishPreviousGVisorRun(ctx, req.host, unit); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}

	}

	if req.role == RoleRun {
		if err := s.clearLegacyClaimLaunch(ctx, req.host); err != nil {
			http.Error(w, "start: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	if s.refuseStart(w, req.host, unit, func() error { return s.ensureHostExeAt(req.host, req.exe) }) {
		return
	}
	// The jit drop-in agrees with this start's owner and decision before
	// systemd may start the unit (rule 4). A gVisor unit has no drop-in of
	// this kind, so the gate does nothing for it; its jit was refused above
	// on the demo box it runs on.
	if _, err := s.jitOwnerGate(ctx, req.host, unit, owner, wantOf(jit), false); err != nil {
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusBadGateway)
		return
	}
	// A sidecar start names its instance's staged build with generations
	// on or off (settings ruling R-EXEC-SIDECAR). With them on, the host
	// slice is the generation parent (spec §7.3): a swap may have raised it
	// to two tiers, and lowering it here would put both generations under
	// one tier's limit. Its restore is the swap owner's, so a populated
	// slice is left alone, exactly as startGen does; a cold slice still gets
	// the tier. With them off, a populated slice was tiered by the
	// instance's own run start of that same recorded build, so leaving it
	// alone keeps the right tier too. A start without exe (a live-link
	// sidecar) sets the tier as before. The exemption is the sidecar's
	// alone: a run unit naming its recorded build starts a cold instance,
	// and sets its tier as a run start always has.
	if req.role == RoleSidecar && req.exe.Path != "" && s.slicePopulated(req.host) {
		s.logf("instance-control: %s: slice populated, leaving its limit to the generation owner", req.host)
	} else if err := s.setTier(ctx, req.host, req.tier); err != nil {
		http.Error(w, "set-property: "+err.Error(), http.StatusBadGateway)
		return
	}
	if family == execsandbox.FamilyGVisor {
		if err := s.prepareGVisorUnit(ctx, req.host, RoleRun); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
	}

	// The egress allow is asserted whether or not the tier was left to
	// the generation owner (#328).
	if err := s.Egress.AssertStart(ctx, req.host); err != nil {
		http.Error(w, "egress: "+err.Error(), http.StatusBadGateway)
		return
	}
	// Never submitted once cancelled (#292): a /stop of this host cancels
	// the attempt before it joins it, and the client may have gone.
	if err := ctx.Err(); err != nil {
		http.Error(w, "start: cancelled before it was submitted: "+err.Error(), http.StatusConflict)
		return
	}
	if err := s.assertDemoUnit(ctx, req.host, unit); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if err := ctx.Err(); err != nil {
		http.Error(w, "start: "+err.Error(), http.StatusConflict)
		return
	}
	if out, err := s.Systemctl(ctx, "start", unit); err != nil {
		http.Error(w, "start: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
		return
	}
	if err := s.demoCgroup(req.host, unit); err != nil {
		if family == execsandbox.FamilyGVisor {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl)
			defer cancel()
			stopErr := s.stopAndProveRun(cleanup, req.host, unit)
			http.Error(w, errors.Join(err, stopErr).Error(), http.StatusBadGateway)
		} else {
			s.abandonUnit(ctx, w, req.host, unit, err.Error(), func(...string) error { return nil })
		}
		return
	}
	if family == execsandbox.FamilyGVisor {
		// A gVisor unit is not a binary jit unit: its show is unchanged.
		inv, err := s.Systemctl(ctx, "show", "-p", "InvocationID", "--value", unit)
		if err != nil {
			http.Error(w, "show: "+err.Error(), http.StatusBadGateway)
			return
		}
		s.logf("instance-control: %s: started %s memory.max=%d", req.host, unit, req.tier.MemoryMax)
		writeJSON(w, http.StatusOK, StartResponse{Unit: unit, Sandbox: s.effectiveSandbox(), InvocationID: strings.TrimSpace(inv)})
		return
	}
	// The unit must run with the MemoryDenyWriteExecute this start decided
	// (#405 decision 8); otherwise it is stopped, its drop-in kept for the
	// next start's gate, and the reload owed.
	inv, ok := s.binaryPlaced(ctx, w, req.host, unit, jit, func(msg string) {
		s.abandonUnit(ctx, w, req.host, unit, msg, func(...string) error { return nil })
	})
	if !ok {
		return
	}
	s.logf("instance-control: %s: started %s%s memory.max=%d%s", req.host, unit, fromVersion(version), req.tier.MemoryMax, jitNote(jit))
	writeJSON(w, http.StatusOK, StartResponse{Unit: unit, Sandbox: s.effectiveSandbox(), InvocationID: inv})
}

// parseShow reads systemctl show's KEY=value lines.
func parseShow(out string) map[string]string {
	m := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

// handleSeed runs the seed oneshot once and returns its retained result.
// The unit's InvocationID is read before and after the first `start`: if
// start left the SAME invocation in place, an earlier request's stop
// never ran (its client disconnected before this fix existed, or the
// agent restarted mid-seed), so this handler stops the stale run and
// starts again rather than reading and returning someone else's result.
//
// The request context ctx is used only up to and including that first
// `start`. From the moment it returns, the unit is this server's
// responsibility to clean up, whether or not the client that asked for
// it is still connected: `start` is the blocking call, and production's
// Systemctl is exec.CommandContext, which kills the systemctl process
// outright when its context is cancelled. A client that hung up while
// `start` was running would otherwise cancel every systemctl call after
// it too: the very next `show` would fail, the handler would 502, and
// the cleanup `stop` after it would never run (fix round 1, item 4). So
// every call from here to the end of the handler runs on ONE context
// (dctx) detached from the request instead. The order is show (the
// fields RemainAfterExit retains), then stop, then wait for the cgroup
// to empty: a populated cgroup after the wait is still reported as a 502
// naming the unit.
//
// A seed may name its executable (settings spec §4.2): the staged build
// the wake recorded. Root validates it as it does a generation's (403 on
// a refusal, before anything is laid out or started) and binds the host's
// app mount to it. Without one the mount is the live link, as before.
func (s *Server) handleSeed(w http.ResponseWriter, r *http.Request) {
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		http.Error(w, execsandbox.ErrRole.Error(), 503)
		return
	}

	req, err := s.parseTierRequest(r, verbShape{tier: true, exe: true, seed: true})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	unit := UnitName(RoleSeed, req.host)
	owner, ownerErr, release, err := s.claimHostOwner(req.host)
	if err != nil {
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusConflict)
		return
	}
	defer release()
	if s.refuseStagedExe(w, req, unit, owner, ownerErr) {
		return
	}
	version, jit := s.resolveBinaryJIT(owner, req.host, req.exe)
	if s.refuseJIT(w, req.host, unit, jit) {
		return
	}
	if s.refuseStart(w, req.host, unit, func() error { return s.ensureHostExeAt(req.host, req.exe) }) {
		return
	}
	// Both submissions below run on the drop-in this gate leaves (rule 4).
	if _, err := s.jitOwnerGate(ctx, req.host, unit, owner, wantOf(jit), false); err != nil {
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusBadGateway)
		return
	}
	if err := s.setTier(ctx, req.host, req.tier); err != nil {
		http.Error(w, "set-property: "+err.Error(), http.StatusBadGateway)
		return
	}
	if err := s.Egress.AssertStart(ctx, req.host); err != nil {
		http.Error(w, "egress: "+err.Error(), http.StatusBadGateway)
		return
	}

	// A oneshot's start job completes when ExecStart exits; RemainAfterExit
	// keeps the unit loaded with its result until the stop below. The
	// start blocks for the whole seed, so the unit is checked before each
	// submission (#405 decision 8): systemd must hold it loaded with the
	// MemoryDenyWriteExecute this start decided.
	// A failed invocation lookup is not proof that none exists (Astra
	// Task 4 review P2-2): a refusal then stops and waits as for one that
	// does.
	invBefore, invErr := s.showValueErr(ctx, "InvocationID", unit)
	if err := checkMDWE(unit, s.showValue(ctx, "MemoryDenyWriteExecute", unit), jit); err != nil {
		s.refuseSeed(ctx, w, req.host, unit, err.Error(), invBefore != "" || invErr != nil)
		return
	}
	startOut, startErr := s.Systemctl(ctx, "start", unit)

	// See the handler doc comment: everything past this point belongs to
	// the server, not the client, so it runs on a context of the server's
	// own rather than one the client's disconnect can cancel.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.seedCleanup())
	defer cancel()

	invAfter := s.showValue(dctx, "InvocationID", unit)
	if invBefore != "" && invBefore == invAfter {
		s.stopUnit(dctx, unit)
		if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
			http.Error(w, execsandbox.ErrRole.Error(), 503)
			return
		}
		if err := checkMDWE(unit, s.showValue(dctx, "MemoryDenyWriteExecute", unit), jit); err != nil {
			s.refuseSeed(dctx, w, req.host, unit, err.Error(), true)
			return
		}
		// The retry is a whole seed run, which systemd lets take up to the
		// unit's TimeoutStartSec, so it runs on a detached context of its
		// own (seedStartBudget), and everything after it on a fresh
		// cleanup context (Astra Task 4 review P1-1).
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), seedStartBudget)
		startOut, startErr = s.Systemctl(rctx, "start", unit)
		rcancel()
		cancel()
		dctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), s.seedCleanup())
		defer cancel()
		// A retry whose invocation cannot be read, or is still the stale
		// one, was submitted and never verified: it is stopped and waited
		// on, and the reload owed, before the refusal. Leaving it running
		// would also strand the NEXT /seed on this same guard forever.
		retry, err := s.showValueErr(dctx, "InvocationID", unit)
		if err != nil {
			s.refuseSeed(dctx, w, req.host, unit, "seed: "+unit+"'s invocation after the retry: "+err.Error(), true)
			return
		}
		if retry == "" || retry == invAfter {
			s.refuseSeed(dctx, w, req.host, unit, "seed: "+unit+" would not leave its stale invocation "+invAfter, true)
			return
		}
	}

	// The result, and the MemoryDenyWriteExecute the seed ran with. A
	// failed show or a disagreeing one is cleaned up as a refused
	// submission is: the reload owed, the unit stopped and waited on.
	out, err := s.Systemctl(dctx, "show", "-p", "InvocationID,Result,ExecMainStatus,ExecMainCode,MemoryDenyWriteExecute", unit)
	if err != nil {
		s.refuseSeed(dctx, w, req.host, unit, "show: "+err.Error(), true)
		return
	}
	m := parseShow(out)
	if err := checkMDWE(unit, m["MemoryDenyWriteExecute"], jit); err != nil {
		msg := err.Error()
		if startErr != nil {
			// A unit systemd could not load shows its defaults, so the
			// start's own failure is kept beside the refusal (Astra Task 4
			// review P3-5).
			msg += "; start: " + strings.TrimSpace(startOut+" "+startErr.Error())
		}
		s.refuseSeed(dctx, w, req.host, unit, msg, true)
		return
	}
	if err := s.stopSeed(dctx, req.host, unit); err != nil {
		http.Error(w, "seed: "+err.Error(), http.StatusBadGateway)
		return
	}
	if startErr != nil && m["Result"] == "" {
		http.Error(w, "start: "+strings.TrimSpace(startOut+" "+startErr.Error()), http.StatusBadGateway)
		return
	}
	s.logf("instance-control: %s: started %s%s memory.max=%d%s", req.host, unit, fromVersion(version), req.tier.MemoryMax, jitNote(jit))
	writeJSON(w, http.StatusOK, SeedResponse{Unit: unit, Sandbox: s.effectiveSandbox(), InvocationID: m["InvocationID"], Result: m["Result"], Status: m["ExecMainStatus"], Code: m["ExecMainCode"]})
}

// seedStartBudget bounds a seed's stale-invocation retry start: above the
// seed unit's TimeoutStartSec=120 (internal/host/units/
// carlos-instance-seed@.service), so systemd, not this context, ends a
// run that overstays.
const seedStartBudget = 150 * time.Second

// seedCleanup is seedCleanupBudget, or 30s.
func (s *Server) seedCleanup() time.Duration {
	if s.seedCleanupBudget > 0 {
		return s.seedCleanupBudget
	}
	return 30 * time.Second
}

// stopSeed stops the seed unit and waits until its cgroup is empty, on
// ctx (handleSeed's detached one). A populated cgroup after the wait is
// the error.
func (s *Server) stopSeed(ctx context.Context, host, unit string) error {
	s.stopUnit(ctx, unit)
	wctx, cancel := context.WithTimeout(ctx, s.waitBudget())
	defer cancel()
	return WaitCgroupEmpty(wctx, s.CgroupRoot, SliceName(host), unit, 50*time.Millisecond)
}

// refuseSeed answers a seed refused on its MemoryDenyWriteExecute, or on a
// final show that could not be read (#405 decision 8): the reload is owed,
// and when the unit has an invocation (stop) it is stopped and its cgroup
// waited on, on a context the client's hang-up cannot cancel, before the
// 502. A wait that fails is named in the answer beside msg.
func (s *Server) refuseSeed(ctx context.Context, w http.ResponseWriter, host, unit, msg string, stop bool) {
	s.markJITReloadOwed()
	if stop {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := s.stopSeed(dctx, host, unit); err != nil {
			msg += "; seed: " + err.Error()
		}
	}
	s.logf("instance-control: %s: %s", host, msg)
	http.Error(w, msg, http.StatusBadGateway)
}

// showValueErr is showValue that keeps the failure: "" with a nil error is
// a value systemd showed as empty, which a failed read is not.
func (s *Server) showValueErr(ctx context.Context, prop, unit string) (string, error) {
	out, err := s.Systemctl(ctx, "show", "-p", prop, "--value", unit)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// showValue reads one systemd property's --value for unit, returning "" on
// any error. It is a probe, not a hard failure path: the caller's own
// later show call is what surfaces a real systemctl error to the client.
func (s *Server) showValue(ctx context.Context, prop, unit string) string {
	out, err := s.Systemctl(ctx, "show", "-p", prop, "--value", unit)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// stopUnit issues `systemctl stop` for unit on ctx, logging rather than
// surfacing a failure to the caller: every call site in handleSeed is
// already past the point where the unit is this server's responsibility,
// not something a failed stop should turn into a different HTTP error for
// the client.
func (s *Server) stopUnit(ctx context.Context, unit string) {
	if _, err := s.Systemctl(ctx, "stop", unit); err != nil {
		s.logf("instance-control: stop %s: %v", unit, err)
	}
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	req, err := parseRequest(r, verbShape{roles: []Role{RoleRun, RoleSeed, RoleSidecar, RoleCmd, RoleWorker, RoleTTY}, gen: true, kill: true, rootfsStop: true, worker: true})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.rootfs() {
		s.stopRootfs(w, r, req)
		return
	}
	if req.gen != 0 {
		s.stopGen(w, r, req)
		return
	}
	unit := UnitName(req.role, req.host)
	if unit == "" {
		http.Error(w, "role "+string(req.role)+" has no binary unit", http.StatusBadRequest)
		return
	}
	if req.role == RoleRun {
		// Every start of this host's run unit in flight is cancelled and
		// joined first, and earlier requests' starts are refused from here
		// on (legacystart.go, #292): once this answers, no start from an
		// earlier request can still be submitted, and the stop below
		// replaces any job a joined start had submitted.
		release, err := s.fenceLegacyStarts(r.Context(), req.host)
		defer release()
		bothFamilies := s.effectiveSandbox() != execsandbox.EffectiveSystemd
		if !bothFamilies {
			var stateErr error
			bothFamilies, stateErr = s.sandboxRunFilesPresent(req.host)
			if stateErr != nil {
				http.Error(w, "stop: "+stateErr.Error(), http.StatusBadGateway)
				return
			}
		}
		if err != nil {
			// Stopped anyway, but not proven final: a start may follow.
			if bothFamilies {
				s.stopRunFamiliesBestEffort(r.Context(), req.host)
			} else {
				_, _ = s.Systemctl(r.Context(), "stop", unit)
			}
			http.Error(w, "stop: "+err.Error(), http.StatusBadGateway)
			return
		}
		if bothFamilies {
			if err := s.stopRunFamilies(r.Context(), req.host); err != nil {
				http.Error(w, "stop: "+err.Error(), http.StatusBadGateway)
				return
			}
			if err := s.clearLegacyClaimLaunch(r.Context(), req.host); err != nil {
				http.Error(w, "stop: "+err.Error(), http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	if out, err := s.Systemctl(r.Context(), "stop", unit); err != nil {
		http.Error(w, "stop: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
		return
	}
	if req.role == RoleRun {
		if err := s.clearLegacyClaimLaunch(r.Context(), req.host); err != nil {
			http.Error(w, "stop: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	if OneShot(req.role) {
		_ = s.cleanCmdExe(r.Context(), req.role, req.host, false)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	req, err := parseRequest(r, verbShape{roles: []Role{RoleRun, RoleSeed, RoleSidecar, RoleCmd, RoleWorker, RoleTTY}, gen: true, rootfsStop: true, worker: true})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	unit := UnitName(req.role, req.host)
	if req.gen != 0 {
		unit = GenUnitName(req.host, req.gen)
	}
	if req.rootfs() {
		unit = rootfsUnitOf(req)
	}
	if unit == "" {
		http.Error(w, "role "+string(req.role)+" has no binary unit", http.StatusBadRequest)
		return
	}
	if req.role == RoleRun && req.gen == 0 && !req.rootfs() {
		for _, sibling := range []string{unit, GVisorUnitName(req.host)} {
			if out, err := s.Systemctl(r.Context(), "reset-failed", sibling); err != nil && !strings.Contains(out+err.Error(), "not loaded") {
				http.Error(w, "reset-failed: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if out, err := s.Systemctl(r.Context(), "reset-failed", unit); err != nil && !strings.Contains(out+err.Error(), "not loaded") {
		http.Error(w, "reset-failed: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSweep stops every instance of the four templates that is not
// inactive or has a job, keyed on the names systemd reports, so a unit
// whose identifier is hashed and whose row is gone is still stopped
// (design §6.7, codex R7-1).
//
// It answers success only when it can account for everything: a start
// root was serving when it began, began while it ran, or is serving when
// it ends, a unit lock
// held or waited on, and a generation start in flight are each reported
// failed (sweepUnsettled), as a unit that would not stop is. No held lock
// is passed over in silence.
func (s *Server) handleSweep(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	startsBefore, unwatch := s.starts.watch()
	defer unwatch()
	targets := map[string]bool{}
	out, err := s.Systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", "--no-pager",
		UnitPrefixGVisor+"*.service", UnitPrefixRun+"*.service", UnitPrefixSeed+"*.service", UnitPrefixSidecar+"*.service", UnitPrefixCmd+"*.service", UnitPrefixTTY+"*.service", UnitPrefixGen+"*.service",
		UnitPrefixRootfs+"*.service", UnitPrefixRootfsGen+"*.service", UnitPrefixRootfsWorker+"*.service", UnitPrefixRootfsCmd+"*.service", UnitPrefixRootfsTTY+"*.service")
	if err != nil {
		http.Error(w, "list-units: "+err.Error(), http.StatusBadGateway)
		return
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		if _, _, ok := ParseUnitName(f[0]); !ok {
			continue
		}
		if f[2] != "inactive" {
			targets[f[0]] = true
		}
	}
	jobs, err := s.Systemctl(ctx, "list-jobs", "--plain", "--no-legend", "--no-pager")
	if err != nil {
		http.Error(w, "list-jobs: "+err.Error(), http.StatusBadGateway)
		return
	}
	for _, line := range strings.Split(jobs, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if _, _, ok := ParseUnitName(f[1]); ok {
			targets[f[1]] = true
		}
	}
	// Every target gets stopped and waited on; a stuck unit is recorded and
	// the sweep continues to the rest rather than aborting on the first one
	// (design §6.7, codex review fix round 2 item 3): a sweep exists to
	// clear the box for the next thing, and giving up after unit one would
	// leave every unit after it running.
	var stopped []string
	failed := map[string]string{}
	for unit := range targets {
		wctx, cancel := context.WithTimeout(ctx, s.waitBudget())
		role, esc, _ := ParseUnitName(unit)
		if role == RoleGVisorRun || strings.HasPrefix(unit, UnitPrefixRun) && s.effectiveSandbox() == execsandbox.EffectiveGVisor {
			err := s.sweepOriginalRun(wctx, esc)
			cancel()
			if err != nil {
				failed[unit] = err.Error()
			} else {
				stopped = append(stopped, unit)
			}
			continue
		}

		if _, err := s.Systemctl(ctx, "stop", unit); err != nil {
			failed[unit] = "stop: " + err.Error()
			cancel()
			continue
		}
		_, esc, _ = ParseUnitName(unit)
		slice := "carlos-instances-" + esc + ".slice"
		if IsRootfsUnit(unit) {
			// A rootfs unit's files go only through the one proof (task 11
			// fix E2): inactive or failed, both groups empty; and only under
			// the unit's lock (fix E6), so a start in flight keeps them.
			err := errRootfsUnitInFlight(unit)
			if hold, ok := s.tryHoldRootfsUnit(unit); ok {
				err = func() error {
					defer hold.release() // on every path, a panic's included (fix L1)
					// slice is the copy's, from the unit's name. A worker
					// may run in a slice of its own, so its group there
					// is proven empty too (spec §6.5), and that slice
					// goes with a proven worker (spec §6.6).
					if err := s.removeRootfsUnitFilesWith(ctx, wctx, hold, slice, unit, 50*time.Millisecond, func() { s.removeRootfsFiles(unit) }, workerUnitGroups(unit)...); err != nil {
						return err
					}
					s.revertStoppedWorkerSlice(ctx, hold, unit)
					return nil
				}()
			}
			cancel()
			if err != nil {
				failed[unit] = err.Error()
				continue
			}
			stopped = append(stopped, unit)
			continue
		}
		// A unit that is still activating has no cgroup yet; wait for
		// systemd to settle it to inactive or failed before trusting an
		// absent cgroup as "swept" (codex review fix round 2 item 4).
		if err := s.waitInactiveOrFailed(wctx, unit, 50*time.Millisecond); err != nil {
			failed[unit] = err.Error()
			cancel()
			continue
		}
		err := WaitCgroupEmpty(wctx, s.CgroupRoot, slice, unit, 50*time.Millisecond)
		cancel()
		if err != nil {
			failed[unit] = err.Error()
			continue
		}
		stopped = append(stopped, unit)
		s.removeGenFiles(unit)
		if role, esc, _ := ParseUnitName(unit); OneShot(role) {
			if iid, ok := Unescape(esc); ok {
				s.removeCmdExe(role, iid)
			}
		}
	}
	s.sweepGenLeftovers(ctx, failed)
	s.sweepUnsettled(startsBefore, failed)
	if len(failed) > 0 {
		writeJSON(w, http.StatusBadGateway, SweepResponse{Units: stopped, Failed: failed})
		return
	}
	writeJSON(w, http.StatusOK, SweepResponse{Units: stopped})
}

// waitInactiveOrFailed polls a unit's ActiveState until systemd reports it
// settled (inactive after a clean stop, failed after one that wasn't),
// bounded by ctx.
func (s *Server) waitInactiveOrFailed(ctx context.Context, unit string, every time.Duration) error {
	var last string
	for {
		if out, err := s.Systemctl(ctx, "show", "-p", "ActiveState", "--value", unit); err == nil {
			last = strings.TrimSpace(out)
			if last == "inactive" || last == "failed" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: ActiveState still %q", unit, last)
		case <-time.After(every):
		}
	}
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if s.DemoBox {
		w.Header().Set("Carlos-Demo-Box", "1")
	}
	if s.Build != "" {
		w.Header().Set(BuildHeader, s.Build)
	}
	rep, ready := s.Ready()
	rep.EdgeFence = s.edgeFenceReport()
	if ready {
		writeJSON(w, http.StatusOK, rep)
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, rep)
}

// Ready returns the last probe verdict, plus the one check that cannot
// wait for the next probe: that this process still runs the installed
// binary (ExeCurrent). Before the first probe has ever run, there is no
// verdict to report, so a synthetic line names that reason explicitly
// rather than answering with an empty Lines (final review, plan 2, item
// 6): a caller reading /ready during startup should see why, not a report
// that looks like every check silently passed.
func (s *Server) Ready() (rep ProbeReport, ready bool) {
	if s.SandboxEnvironment != nil {
		if err := s.SandboxEnvironment(); err != nil {
			if s.effectiveSandbox() != execsandbox.EffectiveSystemd {
				return s.withSandboxState(sandboxReport(err)), false
			}
			// systemd already loaded this process's environment. An on-disk
			// problem blocks updates, but must not block native wakes (R2 N1).
			defer func() {
				rep.ExecSandbox.Blocked = err.Error()
				rep.ExecSandbox.Ready = false
			}()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), DeadlineReady)
	defer cancel()
	if err := s.sandboxAdmission(ctx); err != nil {
		return s.withSandboxState(sandboxReport(err)), false
	}
	drain := s.effectiveSandbox() == execsandbox.EffectiveGVisor
	if !drain {
		var err error
		drain, err = s.sandboxFilesPresent()
		if err != nil {
			return s.withSandboxState(sandboxReport(err)), false
		}
	}
	if drain && s.Systemctl != nil && s.CgroupRoot != "" {
		if err := s.assertSandboxDrain(ctx); err != nil {
			return s.withSandboxState(sandboxReport(err)), false
		}
		if err := s.sweepGVisorBundles(ctx); err != nil {
			return s.withSandboxState(sandboxReport(err)), false
		}
	}

	s.mu.Lock()
	rep, probed := s.report, s.probed
	s.mu.Unlock()
	if !probed {
		rep = ProbeReport{Lines: []VerdictLine{{Check: "probe", Verdict: "fail", Detail: "not yet run"}}}
	}
	if s.ExeCurrent != nil {
		if err := s.ExeCurrent(); err != nil {
			// A copy: the stored report must not grow a line per call.
			rep = ProbeReport{Ready: false, Lines: append(append([]VerdictLine(nil), rep.Lines...),
				VerdictLine{Check: "binary", Verdict: "fail", Detail: err.Error()})}
		}
	}
	return s.withSandboxState(rep), rep.Ready
}

// installedBinaryCurrent is ExeCurrent in production: /proc/self/exe
// resolves to the file this process was started from, even after that
// file was renamed over (the kernel reports it as deleted), and
// os.SameFile compares device and inode, so a service started from the
// previous release's binary answers a mismatch the moment carlos system
// apply renames the new one into place, and keeps answering it until it
// is restarted (#256).
func installedBinaryCurrent() error {
	running, err := os.Stat("/proc/self/exe")
	if err != nil {
		return fmt.Errorf("stat /proc/self/exe: %v", err)
	}
	installed, err := os.Stat(SystemBinary)
	if err != nil {
		return fmt.Errorf("stat %s: %v", SystemBinary, err)
	}
	if !os.SameFile(running, installed) {
		return fmt.Errorf("instance control is running a binary that is no longer %s; restart carlos-instance-control.service", SystemBinary)
	}
	return nil
}

func (s *Server) waitBudget() time.Duration {
	if s.cgroupWaitBudget > 0 {
		return s.cgroupWaitBudget
	}
	return 30 * time.Second
}

// WaitCgroupEmpty waits until the unit's cgroup under the host slice is
// absent or reports "populated 0" in cgroup.events, polling every `every`,
// bounded by ctx and the caller's budget (design §6.5, codex R2-5).
func WaitCgroupEmpty(ctx context.Context, root, slice, unit string, every time.Duration) error {
	return waitCgroupFileEmpty(ctx, filepath.Join(root, parentSlices, slice, unit, "cgroup.events"), unit, every)
}

// waitCgroupFileEmpty is WaitCgroupEmpty on one cgroup.events file, for a
// cgroup that is not under the host slice (a misplaced unit's).
func waitCgroupFileEmpty(ctx context.Context, events, unit string, every time.Duration) error {
	for {
		b, err := os.ReadFile(events)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("%s: %w", unit, err)
		case strings.Contains(string(b), "populated 0"):
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("processes remain in %s", unit)
		case <-time.After(every):
		}
	}
}

// probeLoop runs the probe at start and every ProbeEvery, and beside it
// denyLoop, which keeps the box-address deny current between probes.
func (s *Server) probeLoop(ctx context.Context, firstProbe chan<- struct{}) {
	go s.denyLoop(ctx)
	s.RunProbe(ctx)
	close(firstProbe)
	probeSchedule(ctx, s.RunProbe, func() bool { _, ready := s.Ready(); return ready }, s.ProbeEvery, time.After)
}

// probeRetryFirst is the first wait after a failed probe.
var probeRetryFirst = 10 * time.Second

// probeSchedule re-runs the probe every `every` while it passes. After a
// failure it retries sooner, from probeRetryFirst doubling up to `every`: a
// probe that failed for a passing reason (an update's journal still on
// disk when control started, a runtime set still installing) would
// otherwise keep the box not ready, and refuse every demo build, for a whole
// interval after the reason is gone.
func probeSchedule(ctx context.Context, run func(context.Context), ready func() bool, every time.Duration, after func(time.Duration) <-chan time.Time) {
	retry := probeRetryFirst
	for {
		wait := every
		if ready() {
			retry = probeRetryFirst
		} else {
			wait = min(retry, every)
			retry = min(retry*2, every)
		}
		select {
		case <-ctx.Done():
			return
		case <-after(wait):
			run(ctx)
		}
	}
}

// RunProbe starts the probe unit (a oneshot: start blocks until it exits),
// reads the report it left, and stores the verdict. A fixture that is not
// root:carlos 0640, a probe that could not be started, or a report that
// could not be read all leave the box not ready, with the reason on a
// verdict line; readiness is never the default.
func (s *Server) RunProbe(ctx context.Context) {
	if _, err := s.unitFamily(s.effectiveSandbox(), roleProbe, nil); err != nil {
		s.mu.Lock()
		s.report, s.probed = sandboxReport(err), true
		s.mu.Unlock()
		return
	}

	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		s.runGVisorProbe(ctx)
		return
	}

	if err := s.sandboxAdmission(ctx); err != nil {
		s.mu.Lock()
		s.report, s.probed = sandboxReport(err), true
		s.mu.Unlock()
		return
	}

	ctx, unlock, lockErr := hairpinLocked(ctx)
	defer unlock()
	set := func(r ProbeReport) {
		s.mu.Lock()
		s.report, s.probed = r, true
		s.mu.Unlock()
	}
	if lockErr != nil {
		set(ProbeReport{Lines: []VerdictLine{{Check: "group-hairpin", Verdict: "fail", Detail: lockErr.Error()}}})
		return
	}
	if err := s.FixtureOK(); err != nil {
		set(ProbeReport{Lines: []VerdictLine{{Check: "fixture", Verdict: "fail", Detail: err.Error()}}})
		return
	}
	// The probe binds the same /opt view an instance does, so its sources
	// must exist (#214 item 2), and the resolver allow it checks must be
	// in place (#214 item 3).
	if s.ExeRoot != "" {
		if err := ensureExe(s.ExeRoot, ProbeDirName, SystemBinary, ProbeDirName); err != nil {
			set(ProbeReport{Lines: []VerdictLine{{Check: "probe-exe", Verdict: "fail", Detail: err.Error()}}})
			return
		}
	}
	// The instances slice's fence: the resolver allow, then the deny on the
	// box's own addresses (#367), so both are in place before the first
	// nested start (/ready waits on this probe) and the probe tests what
	// was just set. Both are tried whatever the other did, so each failure
	// is named on its own line, and either one keeps the probe from
	// running. ResolvConf unset (tests of other verbs) skips the fence.
	var resolverLines []VerdictLine
	if s.ResolvConf != "" {
		var fenceFail []VerdictLine
		refused, err := s.allowResolvers(ctx)
		if err != nil {
			fenceFail = append(fenceFail, VerdictLine{Check: "resolver-allow", Verdict: "fail", Detail: err.Error()})
		} else {
			resolverLines = append(resolverLines, resolverLocalLine(refused))
		}
		if err := s.denyLocalAddrs(ctx); err != nil {
			fenceFail = append(fenceFail, VerdictLine{Check: "box-addr-deny", Verdict: "fail", Detail: err.Error()})
		}
		if len(fenceFail) > 0 {
			set(ProbeReport{Lines: fenceFail})
			return
		}
	}
	// The probe unit binds this list; without it the namespace cannot be
	// set up, so the unit is not started at all.
	if s.ExeRoot != "" {
		if err := s.writeProbeBoxAddrs(filepath.Join(s.ExeRoot, ProbeDirName)); err != nil {
			set(ProbeReport{Lines: []VerdictLine{{Check: "box-addrs", Verdict: "fail", Detail: err.Error()}}})
			return
		}
	}
	if out, err := s.Systemctl(ctx, "start", probeUnit); err != nil {
		set(ProbeReport{Lines: []VerdictLine{{Check: "probe-unit", Verdict: "fail", Detail: strings.TrimSpace(out + " " + err.Error())}}})
		return
	}
	b, err := os.ReadFile(s.ProbeOut)
	if err != nil {
		set(ProbeReport{Lines: []VerdictLine{{Check: "probe-output", Verdict: "fail", Detail: err.Error()}}})
		return
	}
	var r ProbeReport
	if err := json.Unmarshal(b, &r); err != nil {
		set(ProbeReport{Lines: []VerdictLine{{Check: "probe-output", Verdict: "fail", Detail: err.Error()}}})
		return
	}
	for _, l := range resolverLines {
		r.Lines = append(r.Lines, l)
		if l.Verdict == "fail" {
			r.Ready = false
		}
	}
	for _, l := range r.Lines {
		if l.Verdict != "ok" {
			s.logf("instance-control: probe: %s %s %s", l.Check, l.Verdict, l.Detail)
		}
	}
	set(s.withStartLines(r))
	s.runRootfsProbe(ctx)
}

// mountpoints are the two bind mounts whose underlying directories
// inspectMountpoints looks under (design §8.2, "Recovery for a layout that
// was unmounted anyway").
var mountpoints = []struct{ name, where string }{
	{"data-instances", "/data/instances"},
	{"run-carlos-instances", "/run/carlos/instances"},
}

// InspectMountpoints runs inspectMountpoints once and keeps its lines for
// every later report. Run calls it before the probe loop starts.
func (s *Server) InspectMountpoints(ctx context.Context) {
	lines := s.inspectMountpoints(ctx)
	for _, l := range lines {
		if l.Verdict != "ok" {
			s.logf("instance-control: %s %s %s", l.Check, l.Verdict, l.Detail)
		}
	}
	s.mu.Lock()
	s.startLines = lines
	s.mu.Unlock()
}

// inspectMountpoints looks UNDER the two bind mounts: in a private mount
// namespace it unmounts each bind and lists the raw mountpoint directory.
// Anything there was written while the layout was unmounted (an operator
// removing units by hand, a boot without the mounts), and the layout
// pass's destination check would otherwise never see it: the mount hides
// it, and the old binary would restore a second database over it on the
// next unmount. The verdict is taken once at start, as root, because
// unmounting in a private namespace needs CAP_SYS_ADMIN; it clears only
// when an operator moves or removes the files and restarts the service.
// An inspection that cannot run (no unshare, no permission) is
// unverified, and does not block readiness on its own: the probe's own
// checks stand, and the unverified line is in every report for the
// operator to see.
func (s *Server) inspectMountpoints(ctx context.Context) []VerdictLine {
	if s.Run == nil {
		return nil
	}
	var lines []VerdictLine
	for _, m := range mountpoints {
		// The listing runs after the umount so it reads the underlying
		// directory; a umount that fails because nothing is mounted there
		// is fine (the listing is then of the directory itself, which is
		// what an unmounted layout looks like), so its error is dropped.
		out, err := s.Run(ctx, "unshare", "-m", "--propagation", "private", "sh", "-c",
			"umount "+m.where+" 2>/dev/null; ls -A "+m.where)
		if err != nil {
			lines = append(lines, VerdictLine{Check: "mountpoint-" + m.name, Verdict: "unverified", Detail: strings.TrimSpace(out + " " + err.Error())})
			continue
		}
		if n := len(strings.Fields(out)); n > 0 {
			lines = append(lines, VerdictLine{Check: "mountpoint-" + m.name, Verdict: "fail",
				Detail: fmt.Sprintf("mountpoint held files while unmounted: %d entries under %s; move or remove them, then restart carlos-instance-control", n, m.where)})
			continue
		}
		lines = append(lines, VerdictLine{Check: "mountpoint-" + m.name, Verdict: "ok"})
	}
	return lines
}

// withStartLines prepends the start inspection to a probe report and
// recomputes Ready: the probe's own verdict, and no start line failing.
// A copy, so the stored report never aliases the probe's slice.
func (s *Server) withStartLines(r ProbeReport) ProbeReport {
	s.mu.Lock()
	start := append([]VerdictLine(nil), s.startLines...)
	s.mu.Unlock()
	if len(start) == 0 {
		return r
	}
	out := r
	out.Lines = append(start, r.Lines...)
	for _, l := range start {
		if l.Verdict == "fail" {
			out.Ready = false
		}
	}
	return out
}

func (s *Server) claimAwareLegacy(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.ClaimStop != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next(w, r)
	}
}
