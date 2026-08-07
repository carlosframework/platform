// Package host is the box side of the platform: `carlos bootstrap` provisions
// a fresh machine (units, dirs, service user), `carlos agent` runs the
// single-box role (edge + activator + release adoption in one process), and
// `carlos adopt` is one immediate adoption pass for the timer unit.
//
// Bootstrap ported from Eleven's bootstrap.go (elevenmessenger/messenger:
// bootstrap.go), radically slimmed: carlos has one long-running unit (the
// edge/agent) plus timers — no sibling-service zoo, no collectors, no SSH
// hardening verbs (those stay app-level concerns).
package host

import (
	"embed"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

// The systemd units ship inside the binary (source of truth:
// internal/host/units), so `carlos bootstrap` can provision a fresh box with
// no separate files to copy. Ported from Eleven's deploy/systemd (renamed,
// same hardening) and titogo's deploy/systemd (litestream + restore-verify).
//
//go:embed units/*.service units/*.timer units/*.socket units/*.path
var unitsFS embed.FS

// serviceUser is the unprivileged account the edge unit runs as; bootstrap
// creates it and hands it the data + runtime dirs. The edge keeps
// CAP_NET_BIND_SERVICE to still bind :80/:443.
const serviceUser = "carlos"

// tmpfilesConf keeps /run/carlos across reboots (/run is tmpfs). Owned by the
// service user so the non-root units can bind their sockets there. The apps
// subdir holds the carlos-app@ tenant sockets: root systemd binds them
// (SocketUser=carlos, 0600), tenants never need path access (the fd is
// passed in), and other=0 on both dirs keeps every non-carlos uid out.
const tmpfilesConf = "d /run/carlos 0750 " + serviceUser + " " + serviceUser + " -\n" +
	"d /run/carlos/apps 0750 " + serviceUser + " " + serviceUser + " -\n"

// enabledUnits are what a live bootstrap turns on: the always-on front door,
// the hourly adoption timer, and the two path units that let the sandboxed
// agent ask a root pass for the halves it cannot do itself: carlos-adopt.path
// (config fast convergence, issue #44) and carlos-stage.path (release staging
// — the agent sees a promotion in seconds but cannot write /opt). The litestream + restore-verify units install
// everywhere but stay inert until an operator stages /data/litestream.env and
// generates /etc/litestream.yml (`carlos ops litestream`) — a box with no
// replication bucket is unaffected.
var enabledUnits = []string{"carlos-edge.service", "carlos-adopt.timer", "carlos-adopt.path", "carlos-stage.path"}

// systemctlPlan is the exact systemctl sequence a live bootstrap runs — and
// the same sequence a staging run (-root <dir>) PRINTS instead of running, so
// the two can never drift into describing different behaviour.
//
// Timers and path units get an explicit `start` after the `enable`, and that
// line is the point of this function: `systemctl enable` writes a .wants
// symlink and stops there, which arms the unit at the NEXT boot and not a
// moment sooner. carlos-adopt.timer sat enabled-but-inactive on the flagship
// for weeks for exactly this reason — symlink present, nothing rebooted, no
// release ever adopted itself, every deploy silently needing a hand-run
// adoption pass. A path unit fails the same way and just as quietly: an
// unstarted carlos-adopt.path watches nothing, so the agent's config-sync
// marker lands in a file no one is reading. A re-run is harmless: starting an
// already-running timer or path unit is a no-op, which keeps bootstrap
// idempotent.
//
// Services are deliberately NOT started. carlos-edge needs its binary at
// /opt/carlos/carlos and /etc/carlos/host.env staged first — neither of which
// bootstrap can do for the operator, which is why it ends by telling them to.
// Starting timers is safe in a way starting services is not: a timer that
// fires before the binary lands just fails one adoption pass and tries again
// on the next tick.
func systemctlPlan(units []string) [][]string {
	plan := [][]string{
		{"daemon-reload"},
		append([]string{"enable"}, units...),
	}
	var armed []string
	for _, u := range units {
		if strings.HasSuffix(u, ".timer") || strings.HasSuffix(u, ".path") {
			armed = append(armed, u)
		}
	}
	if len(armed) > 0 {
		plan = append(plan, append([]string{"start"}, armed...))
	}
	return plan
}

// RunBootstrap is the `carlos bootstrap` verb. Idempotent — safe to re-run.
func RunBootstrap(args []string) {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	root := fs.String("root", "/", "install root; a staging dir writes files only (no user creation, no systemctl)")
	offcloud := fs.Bool("offcloud", false, "off-cloud box: require a staged 0600 credentials file instead of an EC2 instance profile")
	_ = fs.Parse(args)
	if *offcloud {
		if err := bootstrapOffcloud(*root); err != nil {
			log.Fatalf("bootstrap: %v", err)
		}
		return
	}
	if err := bootstrap(*root); err != nil {
		log.Fatalf("bootstrap: %v", err)
	}
}

// bootstrapOffcloud is bootstrap for a box with no EC2 instance profile
// (issue #53 point 4): identical structural work, plus the credential
// preconditions — a staged 0600 credentials file scoped (at IAM) to the
// deployment bucket + this host's own region bucket and nothing else, so
// wrong-region-fails-at-IAM holds off-cloud too. The flag is explicit; no
// IMDS sniffing (the agent's one IMDS probe is already gated for non-EC2).
//
// The credential check runs BEFORE any system mutation: a failed precondition
// leaves the box untouched, same as a failed bootstrap() would.
func bootstrapOffcloud(root string) error {
	cred := filepath.Join(root, "etc", "carlos", "credentials")
	fi, err := os.Stat(cred)
	if err != nil {
		return fmt.Errorf("offcloud: stage the scoped credentials file first: %s (0600, see infra/remote-host.md): %w", cred, err)
	}
	if fi.Mode().Perm() != 0o600 {
		return fmt.Errorf("offcloud: %s must be mode 0600, is %o", cred, fi.Mode().Perm())
	}
	if err := bootstrap(root); err != nil {
		return err
	}
	// Ownership is a live-box-only step, same as ensureServiceUser/chownToService
	// in bootstrap() above — a staging root has no service user to chown to.
	if filepath.Clean(root) == "/" {
		if err := chownToService(cred); err != nil { // same helper the data dirs use
			return err
		}
	}
	fmt.Printf("offcloud bootstrap complete.\n  ensure /etc/carlos/host.env sets:\n    AWS_SHARED_CREDENTIALS_FILE=/etc/carlos/credentials\n  then stage /opt/carlos/carlos and start carlos-edge.service (see infra/remote-host.md)\n")
	return nil
}

// bootstrap provisions (or re-converges) a box under root: units into
// <root>/etc/systemd/system, the standard dirs, the tmpfiles.d entry, and —
// only when root is "/" — the service user, ownership, and the systemctl
// sequence (daemon-reload, enable, and arming the timers; see systemctlPlan).
// A non-"/" root is the staging/test path: files only, with the privileged
// steps printed instead of run.
func bootstrap(root string) error {
	live := filepath.Clean(root) == "/"
	unitDir := filepath.Join(root, "etc", "systemd", "system")
	dataDir := filepath.Join(root, "data")
	runDir := filepath.Join(root, "run", "carlos")

	type dir struct {
		path string
		mode os.FileMode
	}
	dirs := []dir{
		{dataDir, 0o750},
		{filepath.Join(dataDir, "acme"), 0o750},
		{runDir, 0o750},
		// The carlos-app@ tenant sockets (see tmpfilesConf for the perms
		// rationale).
		{filepath.Join(runDir, "apps"), 0o750},
		// The version store + per-host live symlinks (release/versions.go).
		// World-readable/executable so sandboxed instance units can exec their
		// binary; only root (the adopt pass) writes here.
		{filepath.Join(root, "opt", "carlos", "versions"), 0o755},
		{filepath.Join(root, "opt", "carlos", "live"), 0o755},
		// Host-wide config (host.env, 0600 root-owned, staged by the operator).
		{filepath.Join(root, "etc", "carlos"), 0o755},
		// Per-app env files for carlos-app@ tenants (systemd reads them as
		// root before dropping to the unit's DynamicUser, so 0600 root works).
		{filepath.Join(root, "etc", "carlos", "apps"), 0o755},
		{unitDir, 0o755},
		{filepath.Join(root, "etc", "tmpfiles.d"), 0o755},
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			return fmt.Errorf("mkdir %s: %v", d.path, err)
		}
		// MkdirAll's mode is masked by umask, and a pre-existing dir keeps its
		// old mode; force it so re-runs converge (Eleven's staging lesson).
		if err := os.Chmod(d.path, d.mode); err != nil {
			return fmt.Errorf("chmod %s: %v", d.path, err)
		}
	}

	names, err := unitNames()
	if err != nil {
		return err
	}
	for _, name := range names {
		content, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			return fmt.Errorf("read embedded unit %s: %v", name, err)
		}
		path := filepath.Join(unitDir, name)
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return fmt.Errorf("write %s: %v", path, err)
		}
		fmt.Printf("  wrote %s\n", path)
	}

	tmpfilesPath := filepath.Join(root, "etc", "tmpfiles.d", "carlos.conf")
	if err := os.WriteFile(tmpfilesPath, []byte(tmpfilesConf), 0o644); err != nil {
		return fmt.Errorf("write %s: %v", tmpfilesPath, err)
	}
	fmt.Printf("  wrote %s\n", tmpfilesPath)

	if !live {
		fmt.Printf("bootstrap: staged under %s — on a real box (-root /) it would also:\n", root)
		fmt.Printf("  useradd --system --user-group --no-create-home --shell /usr/sbin/nologin %s\n", serviceUser)
		fmt.Printf("  chown -R %s:%s /data /run/carlos\n", serviceUser, serviceUser)
		// Printed, never run: a staging root is how a LIVE box refreshes its
		// unit files (pinfra's update-platform-binary.sh stages into
		// /tmp/carlos-unitstage), so arming anything from here would reach out
		// of the temp root and touch the running system from a command whose
		// entire contract is "write files, change nothing".
		for _, args := range systemctlPlan(enabledUnits) {
			fmt.Printf("  systemctl %s\n", strings.Join(args, " "))
		}
		return nil
	}

	if err := ensureServiceUser(); err != nil {
		return err
	}
	// The units run as serviceUser, so it must own where they read/write
	// (recursive, so it also fixes ownership of any data already present).
	for _, p := range []string{dataDir, runDir} {
		if err := chownToService(p); err != nil {
			return err
		}
	}
	for _, args := range systemctlPlan(enabledUnits) {
		if err := systemctl(args...); err != nil {
			return err
		}
	}
	fmt.Printf("bootstrap: units installed, %s enabled (timers and path units armed, not just symlinked)\n", strings.Join(enabledUnits, " + "))
	fmt.Println("  next: copy the carlos binary to /opt/carlos/carlos, stage /etc/carlos/host.env, then: systemctl start carlos-edge")
	return nil
}

// unitNames lists every embedded unit, sorted (embed.FS ReadDir order).
func unitNames() ([]string, error) {
	entries, err := unitsFS.ReadDir("units")
	if err != nil {
		return nil, fmt.Errorf("read embedded units: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

// ensureServiceUser creates the locked, home-less system user the units run
// as, idempotently.
func ensureServiceUser() error {
	if _, err := user.Lookup(serviceUser); err == nil {
		return nil
	}
	out, err := exec.Command("useradd", "--system", "--user-group",
		"--no-create-home", "--shell", "/usr/sbin/nologin", serviceUser).CombinedOutput()
	if err != nil {
		return fmt.Errorf("create user %s: %v: %s", serviceUser, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// chownToService recursively gives a path to the service user.
func chownToService(path string) error {
	out, err := exec.Command("chown", "-R", serviceUser+":"+serviceUser, path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("chown %s: %v: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
