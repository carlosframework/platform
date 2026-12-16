package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The one-working-channel invariant (ruled by Paul, 2026-11-14): every
// instance of a switched app has a working mail channel at every moment.
// Its build declares --mail submit and its bundle holds <stem>_MAIL_FROM;
// and a switch-off that turns the switch off leaves every instance's bundle
// holding the five <P>_SMTP_* first.
//
// TestSubmissionChannelSimulation drives the console's doors in random
// interleavings, seeded so a failure names its seed and steps: switch on
// and off; promote and rollback; pin; channel moves; instance creation and
// rebinding; environment creation (fork); box arm, disarm and adoption;
// and, before a door, an injected failure at one of its store writes or
// AWS calls. One step races a promote against the switch-on door between
// its preconditions and its switch (P2-1). Scripted interleavings, one for
// each of P2-1 to P2-4, run first, so each is reached on every run. After
// every step the invariant is checked against the store, and a door that
// answered 2xx for an environment of a switched app must have left its
// From there (P2-4).

// simFaultStore fails, once, when armed, the nth store operation under
// prefix: the nth write (Put or Delete), or with reads set the nth
// operation of any kind (Get and List too); with match set, only keys
// holding match count. During a dry pass it sends every operation to an
// overlay instead and counts them (beginDry, endDry), so a fault is drawn
// from the whole range of what the door does.
type simFaultStore struct {
	base    release.Store
	mu      sync.Mutex
	prefix  string
	match   string
	reads   bool
	failAt  int // 0: off
	n       int
	overlay *simOverlay
	dryOps  int
}

var errSimFault = errors.New("simulated store failure")

func (f *simFaultStore) arm(n int) { f.armMatching("", n) }

// armMatching fails the nth write to a key holding match.
func (f *simFaultStore) armMatching(match string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.match, f.reads, f.failAt, f.n = match, false, n, 0
}

// armReads fails the nth operation, read or write, on a key holding match.
func (f *simFaultStore) armReads(match string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.match, f.reads, f.failAt, f.n = match, true, n, 0
}

// armOps fails the nth operation, read or write.
func (f *simFaultStore) armOps(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.match, f.reads, f.failAt, f.n = "", true, n, 0
}

func (f *simFaultStore) beginDry() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overlay, f.dryOps = &simOverlay{base: f.base, objs: map[string][]byte{}, gone: map[string]bool{}}, 0
}

func (f *simFaultStore) endDry() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overlay = nil
	return f.dryOps
}

func (f *simFaultStore) store() release.Store {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.overlay != nil {
		return f.overlay
	}
	return f.base
}

func (f *simFaultStore) hit(key string, read bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(key, f.prefix) {
		return false
	}
	if f.overlay != nil {
		f.dryOps++
		return false
	}
	if f.failAt == 0 || (read && !f.reads) || !strings.Contains(key, f.match) {
		return false
	}
	f.n++
	if f.n == f.failAt {
		f.failAt = 0
		return true
	}
	return false
}

func (f *simFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f.hit(key, true) {
		return nil, "", errSimFault
	}
	return f.store().Get(ctx, key)
}

func (f *simFaultStore) List(ctx context.Context, prefix string) ([]string, error) {
	if f.hit(prefix, true) {
		return nil, errSimFault
	}
	return f.store().List(ctx, prefix)
}

func (f *simFaultStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if f.hit(prefix, true) {
		return nil, errSimFault
	}
	return f.store().ListDirs(ctx, prefix)
}

func (f *simFaultStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if f.hit(key, false) {
		return "", errSimFault
	}
	return f.store().Put(ctx, key, body, ifMatch)
}

func (f *simFaultStore) Delete(ctx context.Context, key string) error {
	if f.hit(key, false) {
		return errSimFault
	}
	return f.store().Delete(ctx, key)
}

// simOverlay is a dry pass's store: reads see the base under the pass's
// own writes, which never reach the base. Its etags and CAS rules are the
// DirStore's (sha256 of the body; "" creates only).
type simOverlay struct {
	base release.Store
	mu   sync.Mutex
	objs map[string][]byte
	gone map[string]bool
}

func (o *simOverlay) Get(ctx context.Context, key string) ([]byte, string, error) {
	o.mu.Lock()
	b, ok := o.objs[key]
	gone := o.gone[key]
	o.mu.Unlock()
	switch {
	case gone:
		return nil, "", fmt.Errorf("overlay: %s: %w", key, os.ErrNotExist)
	case ok:
		return slices.Clone(b), simEtag(b), nil
	}
	return o.base.Get(ctx, key)
}

func (o *simOverlay) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	_, cur, err := o.Get(ctx, key)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if (ifMatch == "" && exists) || (ifMatch != "" && (!exists || cur != ifMatch)) {
		return "", fmt.Errorf("overlay: %s: %w", key, release.ErrCASConflict)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.objs[key] = slices.Clone(body)
	delete(o.gone, key)
	return simEtag(body), nil
}

func (o *simOverlay) Delete(ctx context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.objs, key)
	o.gone[key] = true
	return nil
}

func (o *simOverlay) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := o.base.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	set := map[string]bool{}
	for _, k := range keys {
		if !o.gone[k] {
			set[k] = true
		}
	}
	for k := range o.objs {
		if strings.HasPrefix(k, prefix) {
			set[k] = true
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}

func (o *simOverlay) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	dirs, err := o.base.ListDirs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	set := map[string]bool{}
	for _, d := range dirs {
		set[d] = true
	}
	for k := range o.objs {
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			if i := strings.Index(rest, "/"); i >= 0 {
				set[prefix+rest[:i+1]] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}

// simProvisionerFaults are the AWS calls a switch or an environment walk
// makes, one of which an armed step fails.
var simProvisionerFaults = []string{"EnsureUser", "MintKey", "ReapKeys", "DeleteUser", "SetKeyActive", "DeleteKey"}

// simHookedProvisioner is the in-memory AWS with a hook run before each
// ReapKeys, so a step can pause a door inside its own work.
type simHookedProvisioner struct {
	*mail.MemProvisioner
	beforeReapKeys atomic.Pointer[func(user string)]
	failMintFor    atomic.Pointer[string] // the next MintKey for this user fails
}

func (p *simHookedProvisioner) MintKey(ctx context.Context, user string) (string, string, error) {
	if u := p.failMintFor.Load(); u != nil && *u == user {
		p.failMintFor.Store(nil)
		return "", "", errors.New("simulated AWS failure")
	}
	return p.MemProvisioner.MintKey(ctx, user)
}

func (p *simHookedProvisioner) ReapKeys(ctx context.Context, user string, keep []string) error {
	if h := p.beforeReapKeys.Load(); h != nil {
		(*h)(user)
	}
	return p.MemProvisioner.ReapKeys(ctx, user, keep)
}

type channelSim struct {
	t        *testing.T
	w        *submissionWorld
	rng      *rand.Rand
	faults   *simFaultStore
	prov     *mail.MemProvisioner
	hooked   *simHookedProvisioner
	team     string // a team credential of scope alta
	hosts    []string
	envs     []string // owned environments: "team" and the made ones
	reported map[string]string
	dry      bool // a dry pass: no bookkeeping, no honesty checks
	nextID   int
	steps    []string
}

func newChannelSim(t *testing.T, seed int64) *channelSim {
	t.Helper()
	w := newSubmissionWorld(t, fmt.Sprintf("code-sim-%d", seed))
	ctx := context.Background()
	// The world's route follows edge, a channel no passkey guards, so
	// every serve door is open to the owner's CLI token.
	seedChannel(t, w.fx, "titogo", "edge", "v2")
	seedChannel(t, w.fx, "titogo", "beta", "v2")
	// v1 promoted once, onto canary, which no instance follows yet, so it
	// can be pinned, and created or moved onto (an undeclared head).
	seedChannel(t, w.fx, "titogo", "canary", "v1")
	w.fx.srv.cli.write = newRateLimiter(1<<20, time.Minute)
	rec, etag, err := provision.GetRecordETag(ctx, w.fx.rel, "bab", "titogo", submissionHost)
	if err != nil {
		t.Fatal(err)
	}
	rec.Channel = "edge"
	if err := provision.UpdateRecord(ctx, w.fx.rel, *rec, etag); err != nil {
		t.Fatal(err)
	}
	sim := &channelSim{t: t, w: w, rng: rand.New(rand.NewSource(seed)), prov: w.fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner),
		team:  teamToken(t, w.fx.st, OpsAccountID, fmt.Sprintf("alta-sim-%d", seed), "titogo", "alta"),
		hosts: []string{submissionHost}, envs: []string{"team"}, reported: map[string]string{}}
	sim.faults = &simFaultStore{base: w.fx.srv.cfg.Releases, prefix: "apps/bab/titogo/"}
	w.fx.srv.cfg.Releases = sim.faults
	sim.hooked = &simHookedProvisioner{MemProvisioner: sim.prov}
	w.fx.srv.cfg.MailProvisioner = sim.hooked
	sim.boxTick(true, false)
	return sim
}

// step logs one step, for the failure message.
func (sim *channelSim) step(format string, args ...any) {
	sim.steps = append(sim.steps, fmt.Sprintf(format, args...))
}

func (sim *channelSim) cli(method, path, body string) (int, string) {
	sim.t.Helper()
	st, _, out := rawReq(sim.t, method, sim.w.fx.ts.URL+"/api/cli/apps/bab/titogo"+path, sim.w.owner, body)
	return st, out
}

// resolved is the build a record would serve: its pin, else its channel's
// head ("" when the channel has none).
func (sim *channelSim) resolved(rec provision.Record) string {
	if rec.Pin != "" {
		return rec.Pin
	}
	p, err := release.Channel(context.Background(), sim.w.fx.rel, sim.w.fx.srv.cfg.ReleasePub, "bab", "titogo", rec.Channel)
	if err != nil {
		return ""
	}
	return p.Version
}

func (sim *channelSim) records() []provision.Record {
	sim.t.Helper()
	recs, _, err := provision.ListRecords(context.Background(), sim.w.fx.rel, "bab", "titogo", 1000)
	if err != nil {
		sim.t.Fatal(err)
	}
	return recs
}

// boxTick writes box-1's report, armed or not. A box that adopts serves
// what each record resolves to; a lagging one keeps, for about half the
// hosts it already serves, the build it was serving.
func (sim *channelSim) boxTick(armed, lagging bool) {
	sim.t.Helper()
	versions := map[string]string{}
	for _, rec := range sim.records() {
		if old, ok := sim.reported[rec.Host]; ok && lagging && sim.rng.Intn(2) == 0 {
			versions[rec.Host] = old
			continue
		}
		if v := sim.resolved(rec); v != "" {
			versions[rec.Host] = v
		}
	}
	sim.reported = versions
	b := status.CollectBox(nil, status.Probes{MachineID: "box-1"}, time.Now())
	b.Label = "box-1"
	b.Metrics = &status.BoxMetrics{RouteVersions: maps.Clone(versions), MailerArmed: armed, UpdateSettings: status.UpdateSettingsProtocol}
	if err := status.WriteBox(context.Background(), sim.w.fx.rel, b); err != nil {
		sim.t.Fatal(err)
	}
}

func (sim *channelSim) pick(xs []string) string { return xs[sim.rng.Intn(len(xs))] }

// switched reads the app sender's switch.
func (sim *channelSim) switched() bool {
	sim.t.Helper()
	sn, _, err := mail.GetSender(context.Background(), sim.w.fx.rel, "bab", "titogo", mail.SenderAppID)
	if err != nil {
		sim.t.Fatal(err)
	}
	return mail.Switched(sn)
}

// bundleVars is what an instance bound to env reads: an owned
// environment's bundle alone, else the default bundle under the
// environment's overlay.
func (sim *channelSim) bundleVars(env string) map[string]appconfig.Var {
	sim.t.Helper()
	ctx := context.Background()
	out := map[string]appconfig.Var{}
	var overlay map[string]appconfig.Var
	if env != "" {
		m, _, found, err := appconfig.GetEnvironment(ctx, sim.w.fx.rel, "bab", "titogo", env)
		if err != nil {
			sim.t.Fatal(err)
		}
		if found && m.Owned() {
			return m.Vars
		}
		if found {
			overlay = m.Vars
		}
	}
	def, err := appconfig.Get(ctx, sim.w.fx.rel, "bab", "titogo")
	if err != nil {
		sim.t.Fatal(err)
	}
	maps.Copy(out, def.Vars)
	maps.Copy(out, overlay)
	return out
}

// sendable reports whether the box's mailer would send as from for the
// app: the mailer's own rule (mailwire.CheckFromDomain).
func (sim *channelSim) sendable(sn *mail.Sender, from string) bool {
	at := strings.LastIndexByte(from, '@')
	if at < 0 {
		return false
	}
	domain := strings.ToLower(from[at+1:])
	var granted []string
	if sn.Grant != nil {
		granted = sn.Grant.Domains
	}
	body, _, err := sim.w.fx.rel.Get(context.Background(), mailwire.DomainKey("bab", domain))
	var dv *mailwire.DomainView
	if err == nil {
		dv = &mailwire.DomainView{}
		if json.Unmarshal(body, dv) != nil {
			dv = nil
		}
	}
	return mailwire.CheckFromDomain(granted, domain, "titogo", sim.w.fx.srv.cfg.MailDeployment.Region, dv) == mailwire.FromSendable
}

// declared reports whether version's manifest declares --mail submit.
func (sim *channelSim) declared(version string) bool {
	m, err := release.GetManifest(context.Background(), sim.w.fx.rel, "bab", "titogo", version)
	return err == nil && m.Mail == release.MailSubmit
}

// check asserts the invariant after a step. wasSwitched is the switch
// before it: a step that turned it off must leave every instance on SMTP,
// with a key AWS still holds, active, for a user it still has (P2-3 of
// Fable's final review; and Paul's ruling of 2026-11-14, switch-off checks
// keys). While switched, an instance the agent starts without being able
// to read the switch decides its channel from its bundle
// (activator.MailUnknownSubmits); where that is SMTP, the key must be live
// too (Astra's census review of 76f4f582c; ruled 2026-11-14, switch-on
// removes SMTP settings before deleting the user).
// While switched, every instance resolves to a declared build (and a box
// that has not adopted yet serves a declared one too), and its bundle
// holds a From the box's mailer sends.
func (sim *channelSim) check(wasSwitched bool) {
	sim.t.Helper()
	ctx := context.Background()
	sn, _, err := mail.GetSender(ctx, sim.w.fx.rel, "bab", "titogo", mail.SenderAppID)
	if err != nil || sn == nil || sn.Declared == nil {
		sim.t.Fatalf("sender: %v", err)
	}
	switched := mail.Switched(sn)
	mf, err := mail.MailFromName(sn.Declared.EnvPrefix)
	if err != nil {
		sim.t.Fatal(err)
	}
	host, port, user, pass, from := mail.EnvNames(sn.Declared.EnvPrefix)
	var bad []string
	for _, rec := range sim.records() {
		vars := sim.bundleVars(rec.Environment)
		switch {
		case switched:
			if v := sim.resolved(rec); v != "" && !sim.declared(v) {
				bad = append(bad, fmt.Sprintf("%s serves %s, which does not declare --mail submit", rec.Host, v))
			}
			if v, ok := sim.reported[rec.Host]; ok && !sim.declared(v) {
				bad = append(bad, fmt.Sprintf("%s is still served at %s by a box that has not adopted, which does not declare --mail submit", rec.Host, v))
			}
			if got := vars[mf]; got.Kind != "env" || !sim.sendable(sn, got.Value) {
				bad = append(bad, fmt.Sprintf("%s (environment %q) has no %s the mailer sends (%q)", rec.Host, rec.Environment, mf, got.Value))
			}
			plain := map[string]string{}
			for k, v := range vars {
				plain[k] = v.Value
			}
			if !activator.MailUnknownSubmits(plain) {
				if key := vars[user].Value; key == "" || !sim.keyLive(key) {
					bad = append(bad, fmt.Sprintf("%s (environment %q), started with the switch unreadable, takes SMTP from its bundle, and key %q is not live", rec.Host, rec.Environment, key))
				}
			}
		case wasSwitched:
			for _, k := range []string{host, port, user, pass, from} {
				if _, ok := vars[k]; !ok {
					bad = append(bad, fmt.Sprintf("%s (environment %q) was switched off without %s", rec.Host, rec.Environment, k))
				}
			}
			if key := vars[user].Value; key != "" && !sim.keyLive(key) {
				bad = append(bad, fmt.Sprintf("%s (environment %q) was switched off onto key %s, which no user holds active", rec.Host, rec.Environment, key))
			}
		}
	}
	if len(bad) > 0 {
		sim.t.Fatalf("the invariant broke:\n  %s\nsteps:\n  %s", strings.Join(bad, "\n  "), strings.Join(sim.steps, "\n  "))
	}
}

// keyLive reports whether the in-memory AWS holds key, active, for a user
// it still has.
func (sim *channelSim) keyLive(key string) bool {
	for _, u := range sim.prov.Users {
		if k, ok := u.Keys[key]; ok && k.Active && !u.Deleted {
			return true
		}
	}
	return false
}

// provisionerState is the in-memory AWS's state, for a dry pass to put
// back.
type provisionerState struct {
	Tenants         map[string]bool
	ConfigSets      map[string]string
	Identities      map[string]*mail.MemIdentity
	Users           map[string]*mail.MemUser
	TenantResources map[string]map[string]bool
}

func (sim *channelSim) saveProvisioner() []byte {
	sim.t.Helper()
	b, err := json.Marshal(provisionerState{sim.prov.Tenants, sim.prov.ConfigSets, sim.prov.Identities, sim.prov.Users, sim.prov.TenantResources})
	if err != nil {
		sim.t.Fatal(err)
	}
	return b
}

func (sim *channelSim) restoreProvisioner(b []byte) {
	sim.t.Helper()
	var st provisionerState
	if err := json.Unmarshal(b, &st); err != nil {
		sim.t.Fatal(err)
	}
	sim.prov.Tenants, sim.prov.ConfigSets, sim.prov.Identities, sim.prov.Users, sim.prov.TenantResources =
		st.Tenants, st.ConfigSets, st.Identities, st.Users, st.TenantResources
}

// armFault arms, sometimes, one failure for the next door. A store fault
// is drawn from the whole range of the door's store operations, reads and
// writes, counted in a dry pass of the same door against an overlay (the
// in-memory AWS is put back after it); otherwise one AWS call fails.
func (sim *channelSim) armFault(door func() string) string {
	switch sim.rng.Intn(10) {
	case 0, 1, 2, 3:
		saved := sim.saveProvisioner()
		sim.faults.beginDry()
		sim.dry = true
		door()
		sim.dry = false
		ops := sim.faults.endDry()
		sim.restoreProvisioner(saved)
		if ops == 0 {
			return ""
		}
		n := 1 + sim.rng.Intn(ops)
		sim.faults.armOps(n)
		return fmt.Sprintf(" [store op #%d of %d fails]", n, ops)
	case 4, 5:
		m := simProvisionerFaults[sim.rng.Intn(len(simProvisionerFaults))]
		sim.prov.FailNext = map[string]error{m: errors.New("simulated AWS failure")}
		return " [" + m + " fails]"
	}
	return ""
}

func (sim *channelSim) disarm() {
	sim.faults.arm(0)
	sim.prov.FailNext = nil
}

// do runs one door, maybe with a fault armed, and checks the invariant.
func (sim *channelSim) do(name string, fault bool, door func() string) {
	sim.t.Helper()
	was := sim.switched()
	note := ""
	if fault {
		note = sim.armFault(door)
	}
	out := door()
	sim.disarm()
	sim.step("%s%s -> %s", name, note, out)
	sim.check(was)
}

func short(st int, out string) string {
	if len(out) > 120 {
		out = out[:120]
	}
	return fmt.Sprintf("%d %s", st, out)
}

// The doors.

func (sim *channelSim) switchOn() string {
	st, out := sim.w.submit(sim.t, true)
	return short(st, out)
}

func (sim *channelSim) switchOff() string {
	st, out := sim.w.submit(sim.t, false)
	return short(st, out)
}

func (sim *channelSim) promote(channel, version string) string {
	return short(sim.cli(http.MethodPost, "/promote", fmt.Sprintf(`{"channel":%q,"version":%q,"hotfix":true}`, channel, version)))
}

func (sim *channelSim) rollback(channel string) string {
	return short(sim.cli(http.MethodPost, "/rollback", fmt.Sprintf(`{"channel":%q}`, channel)))
}

func (sim *channelSim) pin(host, version string) string {
	return short(sim.cli(http.MethodPut, "/instances/"+host+"/updates", fmt.Sprintf(`{"pin":%q}`, version)))
}

func (sim *channelSim) move(host, channel string) string {
	return short(sim.cli(http.MethodPost, "/instances/"+host+"/channel", fmt.Sprintf(`{"channel":%q}`, channel)))
}

func (sim *channelSim) create(channel, env string) string {
	sim.nextID++
	host := fmt.Sprintf("sim%d.go.tito.io", sim.nextID)
	st, out := sim.cli(http.MethodPost, "/instances", fmt.Sprintf(`{"host":%q,"region":"ie","channel":%q,"environment":%q,"scope":%q}`, host, channel, env, scopeOf(env)))
	if st/100 == 2 && !sim.dry {
		sim.hosts = append(sim.hosts, host)
	}
	return short(st, out)
}

func (sim *channelSim) rebind(host, env string) string {
	return short(sim.cli(http.MethodPatch, "/instances/"+host, fmt.Sprintf(`{"environment":%q,"scope":%q}`, env, scopeOf(env))))
}

// scopeOf is the scope a person names to bind into env: every owned
// environment here is scope alta's.
func scopeOf(env string) string {
	if env == "" {
		return ""
	}
	return "alta"
}

// madeEnvironment books env when a door made it owned, and checks the
// door's word: a 2xx for a switched app means a From the mailer sends is
// there (P2-4).
func (sim *channelSim) madeEnvironment(door string, env string, st int) {
	if sim.dry {
		return
	}
	ctx := context.Background()
	m, _, found, err := appconfig.GetEnvironment(ctx, sim.w.fx.rel, "bab", "titogo", env)
	if err != nil || !found || !m.Owned() {
		return
	}
	sim.envs = append(sim.envs, env)
	if st/100 != 2 || !sim.switched() {
		return
	}
	sn, _, _ := mail.GetSender(ctx, sim.w.fx.rel, "bab", "titogo", mail.SenderAppID)
	mf, _ := mail.MailFromName(sn.Declared.EnvPrefix)
	if got := m.Vars[mf]; !sim.sendable(sn, got.Value) {
		sim.t.Fatalf("the %s door answered %d for %s, which has no %s the mailer sends\nsteps:\n  %s", door, st, env, mf, strings.Join(sim.steps, "\n  "))
	}
}

// fork creates an owned environment from team.
func (sim *channelSim) fork() string {
	sim.nextID++
	env := fmt.Sprintf("e%d", sim.nextID)
	st, out := sim.cli(http.MethodPost, "/environments/fork", fmt.Sprintf(`{"from":"team","to":%q,"scope":"alta"}`, env))
	sim.madeEnvironment("fork", env, st)
	return short(st, out)
}

// adopt makes a new unowned environment (through the store the doors use,
// as an earlier config write would have) and adopts it into scope alta
// through the door, which mints its credentials: for a switched app, its
// From.
func (sim *channelSim) adopt() string {
	sim.nextID++
	env := fmt.Sprintf("u%d", sim.nextID)
	if _, err := appconfig.ApplyEnvironment(context.Background(), sim.w.fx.srv.cfg.Releases, "bab", "titogo", env,
		map[string]appconfig.Var{"PLAIN": {Kind: "env", Value: "1"}}, nil); err != nil {
		return "setup: " + err.Error()
	}
	st, out := sim.cli(http.MethodPost, "/environments/"+env+"/adopt", `{"scope":"alta"}`)
	sim.madeEnvironment("adopt", env, st)
	return short(st, out)
}

// teamCreate is a team credential's config write that brings a new owned
// environment into being (the team config door).
func (sim *channelSim) teamCreate() string {
	sim.nextID++
	env := fmt.Sprintf("c%d", sim.nextID)
	st, _, out := rawReq(sim.t, http.MethodPut, sim.w.fx.ts.URL+"/api/cli/apps/bab/titogo/config", sim.team,
		fmt.Sprintf(`{"environment":%q,"set":{"TEAM_ONLY":{"kind":"env","value":"1"}}}`, env))
	sim.madeEnvironment("team config", env, st)
	return short(st, out)
}

// release gives an environment back (the release door), which reaps what
// was minted for it.
func (sim *channelSim) release(env string) string {
	st, out := sim.cli(http.MethodPost, "/environments/"+env+"/release", `{}`)
	if st/100 == 2 && !sim.dry {
		sim.envs = slices.DeleteFunc(sim.envs, func(e string) bool { return e == env })
	}
	return short(st, out)
}

func (sim *channelSim) enable() string {
	return short(sim.cli(http.MethodPost, "/email/enable", `{}`))
}

// redeclare re-declares the From, and checks the door's word: a 2xx for a
// switched app means every bundle sends as the new From.
func (sim *channelSim) redeclare(from string) string {
	st, out := sim.cli(http.MethodPost, "/email", fmt.Sprintf(`{"env_prefix":"TITO_SMTP","from":%q}`, from))
	if st/100 == 2 && !sim.dry && sim.switched() {
		for _, env := range append([]string{""}, sim.envs...) {
			if got := sim.bundleVars(env)["TITO_MAIL_FROM"].Value; got != from {
				sim.t.Fatalf("the declare door answered %d for %s, and environment %q still sends as %q\nsteps:\n  %s", st, from, env, got, strings.Join(sim.steps, "\n  "))
			}
		}
	}
	return short(st, out)
}

// reap is the hourly sweep's §7.4 reap, a week on, with a mailer send on
// the record.
func (sim *channelSim) reap() string {
	ctx := context.Background()
	now := time.Now().UTC()
	if !sim.dry {
		_ = sim.w.fx.st.RecordMailCallerSend(ctx, "bab", "titogo", now.Format("2006-01-02"), mail.CallerClassMailer)
	}
	if err := sim.w.fx.srv.reapSubmittedAppUsers(ctx, sim.w.fx.account(sim.t), now.AddDate(0, 0, 8)); err != nil {
		return "error: " + err.Error()
	}
	return "ok"
}

// reapAroundSwitchOff is the hourly reap paused inside its own work (Fable's
// final review, P2-3): it has read the app sender and is about to delete
// the app-level user's keys when a whole switch-off is started. The
// switch-off is given a moment to land. With the reap holding the account
// and app locks, as the switch door does, it cannot: it runs once the reap
// is done, and mints the user again. A reap that held neither went on to
// delete the user the switch-off had just delivered. reached says whether
// the reap got that far.
func (sim *channelSim) reapAroundSwitchOff() (out string, reached bool) {
	user := mail.UserName("bab", "titogo")
	var off string
	var wg sync.WaitGroup
	hook := func(u string) {
		if u != user {
			return
		}
		sim.hooked.beforeReapKeys.Store(nil)
		reached = true
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			off = sim.switchOff()
		}()
		select {
		case <-done:
		case <-time.After(simRaceWait):
		}
	}
	sim.hooked.beforeReapKeys.Store(&hook)
	defer sim.hooked.beforeReapKeys.Store(nil)
	out = sim.reap()
	wg.Wait()
	return out + " | switch-off in between: " + off, reached
}

// raceSwitchOn is the switch-on door with another door started between
// its preconditions and its switch (P2-1 and its kin). The other door is
// given a moment to land; with the app lock held it cannot, and it runs,
// and is judged, once the switch is in.
func (sim *channelSim) raceSwitchOn(name string, other func() string) string {
	var wg sync.WaitGroup
	var raced string
	sim.w.fx.srv.submissionSwitchHook = func(on bool, stage string) {
		if !on || stage != "checked" {
			return
		}
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			raced = other()
		}()
		select {
		case <-done:
		case <-time.After(simRaceWait):
		}
	}
	defer func() { sim.w.fx.srv.submissionSwitchHook = nil }()
	st, out := sim.w.submit(sim.t, true)
	wg.Wait()
	return short(st, out) + " | raced " + name + ": " + raced
}

// createAroundSwitchOn is the other way round (Fable's probe of
// 2026-11-14): a create on canary (v1) that has read its channel is held
// there, before any lock, while a whole switch-on runs, then let go. The
// record write judges under the app lock, now switched, and refuses; a door
// that judged only where it read the channel would write an instance on an
// undeclared build of a switched app.
func (sim *channelSim) createAroundSwitchOn() string {
	sim.nextID++
	host := fmt.Sprintf("sim%d.go.tito.io", sim.nextID)
	var switched string
	var late chan string // the answer of a switch-on still waiting
	hook := func(stage, h string) {
		if stage != instanceCreateAfterChannelCheck || h != host {
			return
		}
		answer := make(chan string, 1)
		go func() {
			st, out := sim.w.submit(sim.t, true)
			answer <- short(st, out)
		}()
		select {
		case switched = <-answer:
		case <-time.After(simRaceWait):
			late = answer
		}
	}
	instanceCreateHook.Store(&hook)
	defer instanceCreateHook.Store(nil)
	st, out := sim.cli(http.MethodPost, "/instances", fmt.Sprintf(`{"host":%q,"region":"ie","channel":"canary"}`, host))
	if st/100 == 2 && !sim.dry {
		sim.hosts = append(sim.hosts, host)
	}
	// A switch-on still waiting on the app lock finishes once the create
	// lets it go.
	if late != nil {
		select {
		case switched = <-late:
		case <-time.After(30 * time.Second):
			switched = "still waiting"
		}
	}
	return short(st, out) + " | switch-on in between: " + switched
}

// races are the doors raced into a switch-on: each, landing between the
// checks and the switch, would put an instance of the app where it has no
// working channel.
func (sim *channelSim) races() map[string]func() string {
	noFrom := ""
	for _, env := range sim.envs {
		if m, _, found, err := appconfig.GetEnvironment(context.Background(), sim.w.fx.rel, "bab", "titogo", env); err == nil && found && m.Owned() {
			if _, ok := m.Vars["TITO_MAIL_FROM"]; !ok {
				noFrom = env
			}
		}
	}
	return map[string]func() string{
		"a promote of v1 to beta": func() string { return sim.promote("beta", "v1") },
		"a create on canary (v1)": func() string { return sim.create("canary", "") },
		"a pin to v1":             func() string { return sim.pin(submissionHost, "v1") },
		"a move to canary (v1)":   func() string { return sim.move(submissionHost, "canary") },
		"a rebind into " + noFrom: func() string {
			if noFrom == "" {
				return "no environment without a From"
			}
			return sim.rebind(submissionHost, noFrom)
		},
	}
}

// ready puts the app off, with the instance on beta, unpinned and adopted
// by an armed box: a switch-on's preconditions then pass.
func (sim *channelSim) ready() {
	if sim.switched() {
		sim.do("switch off", false, sim.switchOff)
	}
	sim.do("unpin", false, func() string { return sim.pin(submissionHost, "") })
	sim.do("move the instance to beta", false, func() string { return sim.move(submissionHost, "beta") })
	sim.do("box tick", false, func() string { sim.boxTick(true, false); return "" })
}

// The scripted interleavings: each reaches one of P2-1 to P2-4, or one of
// the races the one judgement closes.
func (sim *channelSim) scripted() {
	sim.t.Helper()
	// P2-2: a pin to an undeclared build no box has adopted yet.
	sim.do("pin v1 (no box adopts it)", false, func() string { return sim.pin(submissionHost, "v1") })
	sim.do("switch on", false, sim.switchOn)
	sim.do("unpin", false, func() string { return sim.pin(submissionHost, "") })
	sim.boxTick(true, false)
	// P2-4: an environment made while switched, its From's write failing;
	// then an instance created into it, and one rebound into it.
	if !sim.switched() {
		sim.do("switch on", false, sim.switchOn)
	}
	// The adopted environment's third write is its From: the first makes
	// it (the setup), the second marks it owned.
	sim.faults.armMatching(fmt.Sprintf("environments/u%d.json", sim.nextID+1), 3)
	sim.do("adopt, its From's write failing", false, sim.adopt)
	sim.faults.armMatching(fmt.Sprintf("environments/c%d.json", sim.nextID+1), 2)
	sim.do("team config creates an environment, its From's write failing", false, sim.teamCreate)
	for _, env := range sim.envs {
		sim.do("create an instance on edge in "+env, false, func() string { return sim.create("edge", env) })
		sim.do("rebind the instance into "+env, false, func() string { return sim.rebind(submissionHost, env) })
	}
	sim.do("rebind the instance to the default bundle", false, func() string { return sim.rebind(submissionHost, "") })
	sim.boxTick(true, false)
	// P2-1 and its kin: each door raced into a switch-on, and a switch-on
	// run inside a create.
	for _, name := range slices.Sorted(maps.Keys(sim.races())) {
		sim.ready()
		race := sim.races()[name]
		sim.do("switch on, racing "+name, false, func() string { return sim.raceSwitchOn(name, race) })
	}
	sim.ready()
	sim.do("a create on canary (v1) with a switch-on after its channel read", false, sim.createAroundSwitchOn)
	if !sim.switched() {
		sim.ready()
		sim.do("switch on", false, sim.switchOn)
	}
	// P2-A (ruled 2026-11-14): an adopt whose read of the app sender fails
	// answers it, never 200 without a From; a re-declare whose delivery
	// fails, retried unchanged, delivers.
	sim.faults.armReads("email/senders/app.json", 2)
	sim.do("adopt, its read of the sender failing", false, sim.adopt)
	sim.faults.armMatching("config.json", 1)
	sim.do("re-declare hello@, its delivery failing", false, func() string { return sim.redeclare("hello@titogo.bab.oncarlos.com") })
	sim.do("re-declare hello@ again", false, func() string { return sim.redeclare("hello@titogo.bab.oncarlos.com") })
	// Re-declare and enable while switched: a From the mailer sends, then
	// one it does not.
	sim.do("re-declare hello@", false, func() string { return sim.redeclare("hello@titogo.bab.oncarlos.com") })
	sim.do("re-declare elsewhere", false, func() string { return sim.redeclare("x@elsewhere.example") })
	sim.do("enable", false, sim.enable)
	sim.do("reap the app user", false, sim.reap)
	// P2-3: a switch-off whose SMTP delivery fails part-way.
	for _, m := range []string{"MintKey", "EnsureUser"} {
		sim.prov.FailNext = map[string]error{m: errors.New("simulated AWS failure")}
		sim.do("switch off, "+m+" failing", false, sim.switchOff)
	}
	for n := 1; n <= 4; n++ {
		if !sim.switched() {
			break
		}
		sim.faults.arm(n)
		sim.do(fmt.Sprintf("switch off, store write #%d failing", n), false, sim.switchOff)
	}
	sim.do("switch off", false, sim.switchOff)
	// Switch-on's own order: with an instance in team, team's first write
	// (its From), second (the reap of its user) and third failing. Each
	// starts from a clean switch-off, which takes every From out again.
	sim.do("create an instance on edge in team", false, func() string { return sim.create("edge", "team") })
	sim.do("create an instance on edge in the default bundle", false, func() string { return sim.create("edge", "") })
	for n := 1; n <= 3; n++ {
		sim.do("switch off", false, sim.switchOff)
		sim.ready()
		sim.faults.armMatching("environments/team.json", n)
		sim.do(fmt.Sprintf("switch on, team's write #%d failing", n), false, sim.switchOn)
	}
	sim.do("switch on", false, sim.switchOn)
	// P2-3 of Fable's final review: a switch-off started inside a reap
	// paused before its deletes.
	reached := false
	sim.do("the hourly reap, a switch-off started inside it", false, func() string {
		out, r := sim.reapAroundSwitchOff()
		reached = r
		return out
	})
	if !reached {
		sim.t.Fatalf("the reap never reached the app user's keys, so the step proved nothing\nsteps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
	sim.keysChecked()
	sim.do("switch on", false, sim.switchOn)
	for _, env := range slices.Clone(sim.envs) {
		if env != "team" {
			sim.do("release "+env, false, func() string { return sim.release(env) })
		}
	}
}

// switchOnLeavingTheFive is a switch-on whose last write to the default
// bundle (the five out) fails: the app is switched, and the default bundle
// still holds the five, naming the app user's live key, beside its From.
func (sim *channelSim) switchOnLeavingTheFive() {
	sim.t.Helper()
	sim.ready()
	sim.faults.armMatching("config.json", 2)
	sim.do("switch on, the default bundle's last write failing", false, sim.switchOn)
	if !sim.switched() || sim.bundleVars("")["TITO_SMTP_HOST"].Value == "" {
		sim.t.Fatalf("the switch-on did not stop with the five in the default bundle, so the steps after it prove nothing\nsteps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
}

// keysChecked are the steps for Paul's ruling of 2026-11-14 (switch-off
// checks keys): a switch-off that finds a bundle holding the recorded key
// asks AWS whether that key is still live before it skips the mint.
func (sim *channelSim) keysChecked() {
	sim.t.Helper()
	ctx := context.Background()
	user := mail.UserName("bab", "titogo")
	// The key the default bundle names goes, in AWS, before a switch-off.
	// Read as delivered, it would switch every default-bundle instance
	// onto a key no user holds.
	sim.switchOnLeavingTheFive()
	sim.do("AWS loses the app user's key, then switch off", false, func() string {
		key := sim.bundleVars("")["TITO_SMTP_USER"].Value
		if err := sim.prov.DeleteKey(ctx, user, key); err != nil {
			return "setup: " + err.Error()
		}
		return sim.switchOff()
	})
	// A key whose state cannot be read is neither live nor missing: the
	// switch-off stops before it writes the switch, and the app keeps
	// submitting.
	sim.switchOnLeavingTheFive()
	sim.prov.FailNext = map[string]error{"KeyState": errors.New("simulated AWS failure")}
	var st int
	sim.do("switch off, the key's state unreadable", false, func() string {
		var out string
		st, out = sim.w.submit(sim.t, false)
		return short(st, out)
	})
	if st/100 == 2 || !sim.switched() {
		sim.t.Fatalf("a switch-off that could not read a key's state answered %d (switched %v), want a refusal with the switch still on\nsteps:\n  %s", st, sim.switched(), strings.Join(sim.steps, "\n  "))
	}
	// Replace first (ruled by Paul, 2026-11-14; seed 5063 before the fix):
	// the default bundle's five name a live key, but one of them is gone
	// (seed 5063 had a stale From), so the switch-off's Enable walk must
	// mint. The mint fails. The key the bundle names must still be there:
	// a walk that reaped it before minting left a still-switched app's
	// bundle naming a deleted key.
	sim.do("switch off", false, sim.switchOff)
	sim.switchOnLeavingTheFive()
	sim.do("the default bundle loses TITO_SMTP_PORT", false, func() string {
		if _, err := appconfig.Apply(ctx, sim.w.fx.rel, "bab", "titogo", nil, []string{"TITO_SMTP_PORT"}); err != nil {
			return "setup: " + err.Error()
		}
		return "ok"
	})
	sim.prov.FailNext = map[string]error{"MintKey": errors.New("simulated AWS failure")}
	sim.do("switch off, the replacement key's mint failing", false, sim.switchOff)
	if !sim.switched() {
		sim.t.Fatalf("a switch-off whose mint failed turned the switch off\nsteps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
	// The same for an owned environment's walk: a switch-on that stops at
	// team's first reap write leaves team's five naming its live key; one
	// of them goes; the switch-off's EnableEnvironment must mint, and the
	// mint fails.
	sim.do("switch off", false, sim.switchOff)
	sim.ready()
	sim.faults.armMatching("environments/team.json", 2)
	sim.do("switch on, team's reap write failing", false, sim.switchOn)
	if !sim.switched() || sim.bundleVars("team")["TITO_SMTP_HOST"].Value == "" {
		sim.t.Fatalf("the switch-on did not stop with the five in team's bundle, so the steps after it prove nothing\nsteps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
	sim.do("team's bundle loses TITO_SMTP_PORT", false, func() string {
		if _, err := appconfig.ApplyEnvironment(ctx, sim.w.fx.rel, "bab", "titogo", "team", nil, []string{"TITO_SMTP_PORT"}); err != nil {
			return "setup: " + err.Error()
		}
		return "ok"
	})
	teamUser := mail.EnvironmentUserName("bab", "titogo", "team")
	sim.hooked.failMintFor.Store(&teamUser)
	sim.do("switch off, team's replacement key's mint failing", false, sim.switchOff)
	if sim.hooked.failMintFor.Load() != nil {
		sim.hooked.failMintFor.Store(nil)
		sim.t.Fatalf("the switch-off never minted for team, so the step proved nothing\nsteps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
	if !sim.switched() {
		sim.t.Fatalf("a switch-off whose mint failed turned the switch off\nsteps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
	sim.do("switch off", false, sim.switchOff)
}

// random runs n random steps.
func (sim *channelSim) random(n int) {
	sim.t.Helper()
	versions, channels := []string{"v1", "v2"}, []string{"edge", "beta", "canary"}
	froms := []string{"noreply@titogo.bab.oncarlos.com", "hello@titogo.bab.oncarlos.com", "x@elsewhere.example"}
	for i := 0; i < n; i++ {
		switch sim.rng.Intn(20) {
		case 0, 1:
			sim.do("switch on", true, sim.switchOn)
		case 2:
			sim.do("switch off", true, sim.switchOff)
		case 3:
			ch, v := sim.pick(channels), sim.pick(versions)
			sim.do("promote "+v+" to "+ch, true, func() string { return sim.promote(ch, v) })
		case 4:
			ch := sim.pick(channels)
			sim.do("roll back "+ch, true, func() string { return sim.rollback(ch) })
		case 5:
			h, v := sim.pick(sim.hosts), sim.pick(append(slices.Clone(versions), ""))
			sim.do("pin "+h+" to "+v, true, func() string { return sim.pin(h, v) })
		case 6:
			h, ch := sim.pick(sim.hosts), sim.pick(channels)
			sim.do("move "+h+" to "+ch, true, func() string { return sim.move(h, ch) })
		case 7:
			ch, env := sim.pick(channels), sim.pick(append(slices.Clone(sim.envs), ""))
			sim.do("create on "+ch+" in "+env, true, func() string { return sim.create(ch, env) })
		case 8:
			sim.do("fork", true, sim.fork)
		case 9:
			h, env := sim.pick(sim.hosts), sim.pick(append(slices.Clone(sim.envs), ""))
			sim.do("rebind "+h+" to "+env, true, func() string { return sim.rebind(h, env) })
		case 10:
			armed := sim.rng.Intn(3) > 0
			sim.do(fmt.Sprintf("box tick, armed %v", armed), false, func() string { sim.boxTick(armed, false); return "" })
		case 11:
			races := sim.races()
			name := sim.pick(slices.Sorted(maps.Keys(races)))
			sim.do("switch on, racing "+name, false, func() string { return sim.raceSwitchOn(name, races[name]) })
		case 12:
			sim.do("box tick, lagging", false, func() string { sim.boxTick(true, true); return "" })
		case 13:
			sim.do("adopt", true, sim.adopt)
		case 14:
			sim.do("team config creates an environment", true, sim.teamCreate)
		case 15:
			if len(sim.envs) == 0 {
				continue // every environment released
			}
			env := sim.pick(sim.envs)
			sim.do("release "+env, true, func() string { return sim.release(env) })
		case 16:
			sim.do("enable", true, sim.enable)
		case 17:
			f := sim.pick(froms)
			sim.do("re-declare "+f, true, func() string { return sim.redeclare(f) })
		case 18:
			sim.do("the hourly reap", true, sim.reap)
		case 19:
			if sim.rng.Intn(2) == 0 {
				sim.do("box tick, armed", false, func() string { sim.boxTick(true, false); return "" })
			} else {
				sim.do("a create on canary (v1) with a switch-on after its channel read", false, sim.createAroundSwitchOn)
			}
		}
	}
}

// simRaceWait is how long a raced door is given to land before the door
// it races resumes. A door the app lock holds back never lands in it; one
// that is not held back lands in milliseconds.
const simRaceWait = 400 * time.Millisecond

// simSweep is the seed sweep: SUBMISSION_SIM_SEEDS seeds from
// SUBMISSION_SIM_FIRST, each SUBMISSION_SIM_STEPS random steps; by default
// 60 seeds of 150 steps, and seeds 2001, 2007 and 2012 (which once failed
// at 120 steps) among them. Set the variables for a wider sweep.
func simSweep(t *testing.T) (seeds []int64, steps int) {
	t.Helper()
	num := func(name string, def int) int {
		v := os.Getenv(name)
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			t.Fatalf("%s=%q: want a positive number", name, v)
		}
		return n
	}
	first, n := num("SUBMISSION_SIM_FIRST", 2000), num("SUBMISSION_SIM_SEEDS", 60)
	for i := 0; i < n; i++ {
		seeds = append(seeds, int64(first+i))
	}
	return seeds, num("SUBMISSION_SIM_STEPS", 150)
}

// TestSubmissionChannelSimulation runs the scripted interleavings once.
func TestSubmissionChannelSimulation(t *testing.T) {
	sim := newChannelSim(t, 1)
	sim.scripted()
	sim.random(60)
	if testing.Verbose() {
		t.Logf("steps:\n  %s", strings.Join(sim.steps, "\n  "))
	}
}

// The seed sweep, dealt across four top-level tests so the CI gate can run
// them on separate shards: each runs every fourth seed. The fixture sets
// environment variables, so a seed's world cannot run in parallel within
// one test.
func TestSubmissionChannelSweep0(t *testing.T) { runSimSweep(t, 0) }
func TestSubmissionChannelSweep1(t *testing.T) { runSimSweep(t, 1) }
func TestSubmissionChannelSweep2(t *testing.T) { runSimSweep(t, 2) }
func TestSubmissionChannelSweep3(t *testing.T) { runSimSweep(t, 3) }

func runSimSweep(t *testing.T, part int) {
	seeds, steps := simSweep(t)
	for i, seed := range seeds {
		if i%4 != part {
			continue
		}
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			// The random steps fail store reads, an image key apply's too:
			// its record stands and the next key change or ship retries.
			laxImageKeyWitness(t)
			sim := newChannelSim(t, seed)
			sim.random(steps)
			if testing.Verbose() {
				t.Logf("%d steps; switched at the end: %v\nsteps:\n  %s", len(sim.steps), sim.switched(), strings.Join(sim.steps, "\n  "))
			}
		})
	}
}
