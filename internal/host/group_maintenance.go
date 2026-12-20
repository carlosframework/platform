package host

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/release"
)

const groupMaintenanceDir = "/run/carlos-group-maintenance"
const groupInstallUsed = "group-install-used"

var errGroupMaintenance = errors.New("group_maintenance_required")
var groupTransactionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

// Only the deployment operator writes permits, over Session Manager after
// exact Standby and both target-group deregistration readbacks. Root cannot
// establish those cloud facts locally. The receipt is never an authority input.
type groupMaintenancePermit struct {
	V             int    `json:"v"`
	Account       string `json:"account"`
	Region        string `json:"region"`
	Group         string `json:"group"`
	Instance      string `json:"iid"`
	BootID        string `json:"boot_id"`
	ConfigDigest  string `json:"config_digest"`
	Transaction   string `json:"transaction"`
	Phase         string `json:"phase"`
	Action        string `json:"action"`
	OldSHA256     string `json:"old_sha256"`
	NewSHA256     string `json:"new_sha256"`
	Expires       int64  `json:"expires"`
	AllowRollback bool   `json:"allow_rollback"`
}

type groupMaintenance struct {
	dir     string
	owner   int
	bootID  func() string
	read    func(string, int, os.FileMode) ([]byte, error)
	permit  *groupMaintenancePermit
	used    map[string]bool
	cleared map[string]bool
	initial bool
	// Tests can count clears without changing the host's network state.
	clearHairpin func() error
}

func (a *systemApplier) maintenance() *groupMaintenance {
	if a.groupMaintenance == nil {
		a.groupMaintenance = &groupMaintenance{dir: groupMaintenanceDir, read: hostenv.ReadGroupFile, bootID: func() string { return readBootID(bootIDPath) }}
	}
	return a.groupMaintenance
}

// liveEtc is the box's own /etc as the agent's legs name it; a test seam.
var liveEtc = "/etc"

// Lstat first preserves fixed-box behavior in staging trees. Any present or
// unreadable marker requires the strict reader; a flag cannot turn it off.
//
// On a managed box the live /etc's marker is not group configuration any
// consumer acts on (liveBoxManaged): in an agent, its entry decision
// already refused workloads for it; in a root process with no such
// decision, root's own read of the root-owned identity (rootManagedBox)
// says managed. Staging trees and other etc roots keep their marker.
func groupMarkerPresent(etc string) bool {
	if filepath.Clean(etc) == liveEtc && liveBoxManaged() {
		return false
	}
	_, err := os.Lstat(filepath.Join(etc, "carlos", "group.json"))
	return !errors.Is(err, os.ErrNotExist)
}
func (a *systemApplier) maintenanceConfig() (*hostenv.GroupConfig, error) {
	if !groupMarkerPresent(a.etcDir) {
		return nil, nil
	}
	g := a.maintenance()
	b, err := g.read(filepath.Join(a.etcDir, "carlos", "group.json"), g.owner, 0644)
	if err != nil {
		return nil, errors.Join(errGroupMaintenance, err)
	}
	c, err := hostenv.ParseGroupConfig(b)
	if err != nil || c.BootID != g.bootID() {
		return nil, errGroupMaintenance
	}
	return &c, nil
}
func groupDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == s
}

// Called under the apply lock before mutation. Each process consumes an action
// once, durably, before its first side effect. A crash requires a new operator
// decision; changing phases or replaying the same permit cannot replay it.
func (a *systemApplier) requireGroupMaintenance(action string, alternatives ...string) error {
	c, err := a.maintenanceConfig()
	if err != nil || c == nil {
		return err
	}
	g := a.maintenance()
	if err := checkGroupMaintenanceDirectory(g.dir, g.owner); err != nil {
		return err
	}
	b, err := g.read(filepath.Join(g.dir, "permit.json"), g.owner, 0600)
	if err != nil {
		return errors.Join(errGroupMaintenance, err)
	}
	p, err := a.validateMaintenancePermit(b, c)
	if err != nil {
		return err
	}
	if slices.Contains(alternatives, p.Action) {
		action = p.Action
	}
	if action != "check" && action != p.Action && !(action == "rollback" && p.AllowRollback && p.Action == "apply") {
		return errGroupMaintenance
	}
	if err := a.validateMaintenanceArtifact(p); err != nil {
		return err
	}
	if action == "check" {
		return a.maintenanceUnconsumed(p)
	}
	if g.used[action] && g.cleared[action] {
		return nil
	}
	if !g.used[action] {
		if err := consumeGroupAction(g.dir, "used-"+p.Transaction+"-"+action, g.owner); err != nil {
			return errors.Join(errGroupMaintenance, err)
		}
		if g.used == nil {
			g.used = map[string]bool{}
		}
		g.used[action] = true
		g.permit = &p
	}
	// Tombstone the process maintenance is about to stop, never its successor.
	// Retry a failed clear before mutation; after success, only revalidate.
	if err := a.clearGroupHairpin(); err != nil {
		return err
	}
	if g.cleared == nil {
		g.cleared = map[string]bool{}
	}
	g.cleared[action] = true
	return nil
}

// The operator writer and the mutation guard use the same field checks.
func (a *systemApplier) validateMaintenancePermit(b []byte, c *hostenv.GroupConfig) (groupMaintenancePermit, error) {
	var p groupMaintenancePermit
	if decodeMaintenancePermit(b, &p) != nil || p.V != 1 || p.Account != c.Account || p.Region != c.AWSRegion || p.Group != c.Group || p.Instance != c.InstanceID || p.BootID != c.BootID || p.ConfigDigest != c.ConfigDigest || !groupTransactionID.MatchString(p.Transaction) || p.Phase != "mutation" || !a.ops.now().Before(time.Unix(p.Expires, 0)) || !groupDigest(p.OldSHA256) || !groupDigest(p.NewSHA256) {
		return p, errGroupMaintenance
	}
	switch p.Action {
	case "apply", "rollback", "repair", "install":
	default:
		return p, errGroupMaintenance
	}
	return p, nil
}

// The installed binary must be one of the exact operator-authorized artifacts.
// The release verifier independently verifies new code before installation.
func (a *systemApplier) validateMaintenanceArtifact(p groupMaintenancePermit) error {
	g := a.maintenance()
	if g.permit != nil && *g.permit != p {
		return errGroupMaintenance
	}
	if !groupArtifactHolds(systemBinaryPath(a.optDir), p.OldSHA256) && !groupArtifactHolds(systemBinaryPath(a.optDir), p.NewSHA256) {
		return errGroupMaintenance
	}
	return nil
}

func (a *systemApplier) maintenanceUnconsumed(p groupMaintenancePermit) error {
	g := a.maintenance()
	if !g.used[p.Action] {
		if _, err := os.Lstat(filepath.Join(g.dir, "used-"+p.Transaction+"-"+p.Action)); !errors.Is(err, os.ErrNotExist) {
			return errGroupMaintenance
		}
	}
	return nil
}

// groupTargetCheck is groupTarget's checks without its effects: the
// permit's fields, its action, the installed artifact and path's digest,
// read and compared, with nothing consumed and the hairpin left alone.
// The activation guard (proxyfeature.go) runs between it and groupTarget,
// so a refusal leaves the permit as it was.
func (a *systemApplier) groupTargetCheck(path string, rollback bool) error {
	c, err := a.maintenanceConfig()
	if err != nil || c == nil {
		return err
	}
	g := a.maintenance()
	if err := checkGroupMaintenanceDirectory(g.dir, g.owner); err != nil {
		return err
	}
	b, err := g.read(filepath.Join(g.dir, "permit.json"), g.owner, 0600)
	if err != nil {
		return errors.Join(errGroupMaintenance, err)
	}
	p, err := a.validateMaintenancePermit(b, c)
	if err != nil {
		return err
	}
	action, want := "apply", p.NewSHA256
	if rollback {
		action, want = "rollback", p.OldSHA256
	}
	if action != p.Action && !(action == "rollback" && p.AllowRollback && p.Action == "apply") {
		return errGroupMaintenance
	}
	if err := a.validateMaintenanceArtifact(p); err != nil {
		return err
	}
	if !groupArtifactHolds(path, want) {
		return errGroupMaintenance
	}
	return nil
}

func (a *systemApplier) groupTarget(path string, rollback bool) error {
	if !groupMarkerPresent(a.etcDir) {
		return nil
	}
	action := "apply"
	if rollback {
		action = "rollback"
	}
	if err := a.requireGroupMaintenance(action); err != nil {
		return err
	}
	p := a.maintenance().permit
	want := p.NewSHA256
	if rollback {
		want = p.OldSHA256
	}
	if !groupArtifactHolds(path, want) {
		return errGroupMaintenance
	}
	return nil
}

// Initial installation is a separate, one-use root permission. Its marker is
// persistent across reboot and consumed before any installation or edge start.
func (a *systemApplier) requireGroupInstall() error {
	c, err := a.maintenanceConfig()
	if err != nil || c == nil {
		return err
	}
	g := a.maintenance()
	if _, err := os.Lstat(filepath.Join(a.etcDir, "carlos", groupInstallUsed)); !errors.Is(err, os.ErrNotExist) {
		return a.requireGroupMaintenance("install")
	}
	if !a.ops.now().Before(time.Unix(c.Deadline, 0)) || a.ops.edgeStartedThisBoot() {
		return errGroupMaintenance
	}
	if err := consumeGroupAction(filepath.Join(a.etcDir, "carlos"), groupInstallUsed, g.owner); err != nil {
		return err
	}
	g.initial = true
	return nil
}
func (a *systemApplier) groupInstallTarget(digest string) error {
	if !groupMarkerPresent(a.etcDir) || a.maintenance().initial {
		return nil
	}
	if err := a.requireGroupMaintenance("install"); err != nil {
		return err
	}
	if a.maintenance().permit.NewSHA256 != digest {
		return errGroupMaintenance
	}
	return nil
}

// groupAutomaticUnits change a box by themselves, outside any maintenance
// permit, so a group member keeps each one masked. The image helper's
// installer is one: it fetches and starts the helper on its own retries,
// and a group box has no image resizing.
var groupAutomaticUnits = []string{systemUpdatePathUnit, "carlos-system-update.service", systemRecoverUnit, imageEnsureUnit}

func groupAutomaticUnit(u string) bool {
	return slices.Contains(groupAutomaticUnits, u)
}
func groupManualUnits(units []string) []string {
	out := make([]string, 0, len(units))
	for _, u := range units {
		if !groupAutomaticUnit(u) {
			out = append(out, u)
		}
	}
	return out
}
func preserveGroupUnits(etc string) error {
	unitDir := filepath.Join(etc, "systemd", "system")
	drop := filepath.Join(unitDir, "carlos-edge.service.d")
	if err := os.MkdirAll(drop, 0755); err != nil {
		return err
	}
	if err := writeFileDurable(filepath.Join(drop, "50-group.conf"), []byte(groupUnitProtection), 0644); err != nil {
		return err
	}
	for _, u := range groupAutomaticUnits {
		path := filepath.Join(unitDir, u)
		if to, err := os.Readlink(path); err == nil && to == "/dev/null" {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Symlink("/dev/null", path); err != nil {
			return err
		}
	}
	return nil
}

func groupInstallationConsumed(etc string) bool {
	_, err := os.Lstat(filepath.Join(etc, "carlos", groupInstallUsed))
	return !errors.Is(err, os.ErrNotExist)
}
func guardGroupBootstrap() (func(), error) {
	a := &systemApplier{etcDir: "/etc", optDir: release.OptDir(), ops: productionSysOps()}
	return a.guardGroupBootstrap()
}
func (a *systemApplier) guardGroupBootstrap() (func(), error) {
	if err := os.MkdirAll(a.rootDir(), 0755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(a.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (func(), error) { lock.Close(); return nil, err }
	if err := flockExclusiveNonblock(lock); err != nil {
		return fail(err)
	}
	a.resetGroupMaintenance()
	c, err := a.maintenanceConfig()
	if err != nil || c == nil {
		return fail(errGroupMaintenance)
	}
	if groupInstallationConsumed(a.etcDir) {
		if err := a.requireGroupMaintenance("repair"); err != nil {
			return fail(err)
		}
	} else if c.BootID != a.maintenance().bootID() || !a.ops.now().Before(time.Unix(c.Deadline, 0)) || a.ops.edgeStartedThisBoot() {
		return fail(errGroupMaintenance)
	}
	// Created by root, outside the recursive service-user ownership plan.
	if err := os.Mkdir(a.maintenance().dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return fail(err)
	}
	if err := checkGroupMaintenanceDirectory(a.maintenance().dir, a.maintenance().owner); err != nil {
		return fail(err)
	}
	return func() { lock.Close() }, nil
}

// Permit keys are exact and unique; encoding/json alone accepts duplicate and
// case-insensitive keys, which are ambiguous in an authorization document.
func decodeMaintenancePermit(b []byte, p *groupMaintenancePermit) error {
	if len(b) > 4096 {
		return errGroupMaintenance
	}
	d := json.NewDecoder(bytes.NewReader(b))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return errGroupMaintenance
	}
	allowed := map[string]bool{"v": true, "account": true, "region": true, "group": true, "iid": true, "boot_id": true, "config_digest": true, "transaction": true, "phase": true, "action": true, "old_sha256": true, "new_sha256": true, "expires": true, "allow_rollback": true}
	seen := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || !allowed[key] || seen[key] {
			return errGroupMaintenance
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || string(value) == "null" {
			return errGroupMaintenance
		}
	}
	if len(seen) != len(allowed) {
		return errGroupMaintenance
	}
	return strictGroupJSON(b, p)
}
func (a *systemApplier) groupStageDigest(digest string) error {
	if !groupMarkerPresent(a.etcDir) || a.maintenance().initial {
		return nil
	}
	if err := a.requireGroupMaintenance("apply", "install"); err != nil {
		return err
	}
	p := a.maintenance().permit
	if (p.Action != "apply" && p.Action != "install") || p.NewSHA256 != digest {
		return errGroupMaintenance
	}
	return nil
}
func (a *systemApplier) groupExecutable(path string) error {
	if !groupMarkerPresent(a.etcDir) {
		return nil
	}
	if err := a.requireGroupMaintenance("apply", "rollback"); err != nil {
		return err
	}
	p := a.maintenance().permit
	if !groupArtifactHolds(path, p.OldSHA256) && !groupArtifactHolds(path, p.NewSHA256) {
		return errGroupMaintenance
	}
	return nil
}

func (a *systemApplier) resetGroupMaintenance() {
	if g := a.groupMaintenance; g != nil {
		g.permit = nil
		g.used = nil
		g.cleared = nil
		g.initial = false
	}
}

func groupArtifactHolds(path, digest string) bool {
	state, err := slotState(path, digest)
	return err == nil && state == slotHolds
}
