package host

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"strings"
	"testing"
	"time"
)

type roleReadStore struct {
	*release.DirStore
	root   string
	gets   int
	fail   string
	during func()
}

func (s *roleReadStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	if strings.HasPrefix(k, boxroles.Scope+"/") {
		s.gets++
		if s.during != nil {
			f := s.during
			s.during = nil
			f()
		}
		if s.fail == k {
			return nil, "", errors.New("read failed")
		}
	}
	return s.DirStore.Get(ctx, k)
}
func roleEnv(k string) string {
	switch k {
	case "CARLOS_GROUP_ADMISSION":
		return "1"
	case "CARLOS_CHANGE_INDEX":
		return "read"
	}
	return ""
}
func roleReaderFixture(t *testing.T) (*boxRoleReader, *roleReadStore, *release.ChangeWatch, *boxroles.Role, *bool) {
	t.Helper()
	dir := t.TempDir()
	s := &roleReadStore{DirStore: release.NewDirStore(dir), root: dir}
	s.EnableChangeIndex()
	w := release.NewChangeWatch(s)
	if _, err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	role, known := boxroles.Booting, false
	r, err := newBoxRoleReader(roleEnv, w, s, "box", "ie", func(v boxroles.Role, ok bool) error { role, known = v, ok; return nil })
	if err != nil {
		t.Fatal(err)
	}
	return r, s, w, &role, &known
}
func TestRoleScopeBudget(t *testing.T) {
	r, s, w, role, known := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	r.pass(ctx, now)
	if s.gets != 2 || *role != boxroles.Serve || !*known {
		t.Fatalf("first %d %s %v", s.gets, *role, *known)
	}
	r.pass(ctx, now.Add(time.Minute))
	if s.gets != 2 {
		t.Fatal(s.gets)
	}
	if _, err := s.Put(ctx, "control/box-roles/box.json", []byte(`{"role":"drain"}`), ""); err != nil {
		t.Fatal(err)
	}
	w.Poll(ctx)
	r.pass(ctx, now.Add(2*time.Minute))
	if s.gets != 4 || *role != boxroles.Drain {
		t.Fatalf("change %d %s", s.gets, *role)
	}
}
func TestRoleReadGateBackstop(t *testing.T) {
	r, s, w, role, _ := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	r.pass(ctx, now)
	// Bypass the index writer to model a saved role whose index bump was lost.
	raw := release.NewDirStore(s.root)
	raw.Put(ctx, "control/box-roles/box.json", []byte(`{"role":"drain"}`), "")
	r.pass(ctx, now.Add(r.gate.MaxAge()-time.Second))
	if s.gets != 2 {
		t.Fatal(s.gets)
	}
	r.pass(ctx, now.Add(r.gate.MaxAge()))
	if s.gets != 4 || *role != boxroles.Drain {
		t.Fatalf("backstop %d %s", s.gets, *role)
	}
	_, etag, _ := s.DirStore.Get(ctx, "control/box-roles/box.json")
	s.Put(ctx, "control/box-roles/box.json", []byte(`{"role":"serve"}`), etag)
	w.Poll(ctx)
	s.during = func() {
		s.Put(ctx, "control/box-roles/@region-ie.json", []byte(`{"role":"platform"}`), "")
		w.Poll(ctx)
	}
	r.pass(ctx, now.Add(34*time.Minute))
	before := s.gets
	// Another reader already consumed moved; generation captured before GET is still due.
	w.Poll(ctx)
	r.pass(ctx, now.Add(34*time.Minute+time.Second))
	if s.gets != before+2 {
		t.Fatalf("lost racing change %d -> %d", before, s.gets)
	}
}
func TestRoleUnreadableIsClosed(t *testing.T) {
	r, s, _, role, known := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	s.fail = "control/box-roles/box.json"
	r.pass(ctx, now)
	if *role != boxroles.Booting || *known {
		t.Fatal(*role, *known)
	}
	s.fail = ""
	s.Put(ctx, "control/box-roles/box.json", []byte(`{"role":"platform"}`), "")
	r.pass(ctx, now.Add(5*time.Second))
	if *role != boxroles.Platform || !*known {
		t.Fatal(*role, *known)
	}
	s.fail = "control/box-roles/@region-ie.json"
	r.pass(ctx, now.Add(34*time.Minute))
	if *role != boxroles.Platform || *known {
		t.Fatal(*role, *known)
	}
}
func TestRoleBackoffBudget(t *testing.T) {
	r, s, w, _, known := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	s.fail = "control/box-roles/@region-ie.json"
	var attempts []int
	for sec := 0; sec < 3600; sec++ {
		before := s.gets
		r.pass(ctx, now.Add(time.Duration(sec)*time.Second))
		if s.gets != before {
			attempts = append(attempts, sec)
		}
	}
	if s.gets > 128 || len(attempts) < 5 {
		t.Fatalf("gets %d attempts %v", s.gets, attempts)
	}
	for i, want := range []int{0, 5, 15, 35, 75, 135} {
		if attempts[i] != want {
			t.Fatal(attempts[:6])
		}
	}
	s.fail = ""
	w.Poll(ctx)
	r.pass(ctx, now.Add(2*time.Hour))
	if !*known {
		t.Fatal("no recovery")
	}
}
func TestRoleDisarmed(t *testing.T) {
	for _, flag := range []string{"", "reed", "read"} {
		reads := 0
		get := func(k string) string {
			if k == "CARLOS_GROUP_ADMISSION" {
				return "1"
			}
			if k == "CARLOS_CHANGE_INDEX" {
				return flag
			}
			return ""
		}
		if r, err := newBoxRoleReader(get, nil, nil, "box", "ie", func(boxroles.Role, bool) error { reads++; return nil }); err == nil || r != nil || reads != 0 {
			t.Fatal("disarmed reader", r, err, reads)
		}
	}
	if r, err := newBoxRoleReader(func(string) string { return "" }, nil, nil, "", "", nil); r != nil || err != nil {
		t.Fatal("non-P3", r, err)
	}
}

type rolePublication struct {
	role                                boxroles.Role
	admitted, drained                   bool
	acks                                int
	reads                               int
	publishedRole                       boxroles.Role
	publishedAdmitted, publishedDrained bool
}

func (p *rolePublication) EdgesRole() (boxroles.Role, bool, bool) {
	p.reads++
	return p.role, p.admitted, p.drained
}
func (p *rolePublication) EdgesPublished(role boxroles.Role, admitted, drained bool) {
	p.acks++
	p.publishedRole, p.publishedAdmitted, p.publishedDrained = role, admitted, drained
}

type roleWriteFail struct {
	release.Store
	fail   bool
	during func()
}

func (s *roleWriteFail) Put(ctx context.Context, k string, b []byte, e string) (string, error) {
	if s.fail {
		return "", errors.New("write failed")
	}
	if s.during != nil {
		f := s.during
		s.during = nil
		f()
	}
	return s.Store.Put(ctx, k, b, e)
}
func TestRolePublisherAck(t *testing.T) {
	ctx := context.Background()
	s := &roleWriteFail{Store: release.NewDirStore(t.TempDir()), fail: true}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "shop.example.com")
	p := &rolePublication{role: boxroles.Serve}
	ident := edgesFile{Box: "box", RoleSource: p}
	var last []byte
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last); err == nil || p.acks != 0 {
		t.Fatal(err, p.acks)
	}
	s.fail = false
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last); err != nil || p.acks != 1 {
		t.Fatal(err, p.acks)
	}
	edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last)
	if p.acks != 1 {
		t.Fatal("unchanged acknowledged")
	}
	p.admitted = true
	edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last)
	if p.acks != 2 {
		t.Fatal("role change not published")
	}
	body, _, _ := s.Get(ctx, edgesFileKey("box"))
	var f map[string]json.RawMessage
	json.Unmarshal(body, &f)
	if string(f["box_role"]) != `"serve"` || string(f["admitted"]) != "true" || string(f["drained"]) != "false" {
		t.Fatal(string(body))
	}
}
func TestRoleFieldsAreNotHostRoles(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "shop.example.com")
	var last []byte
	edgesFilePass(ctx, s, reg, edgesFile{Box: "box"}, "203.0.113.1", &last)
	body, _, _ := s.Get(ctx, edgesFileKey("box"))
	for _, key := range []string{"box_role", "admitted", "drained", "namespace"} {
		if strings.Contains(string(body), `"`+key+`"`) {
			t.Fatal(string(body))
		}
	}
	var f edgesFile
	json.Unmarshal(body, &f)
	if f.Hosts["shop.example.com"].Role != "home" {
		t.Fatal(f.Hosts)
	}
}

func TestRoleUnusableWatchAndApplicationBackoff(t *testing.T) {
	r, s, w, role, known := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	r.pass(ctx, now)
	// A failed shared index observation does not become an every-pass reader,
	// even when both desired-role objects themselves remain readable.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	w.Poll(cancelled)
	r.pass(ctx, now.Add(time.Second))
	before := s.gets
	if !*known || *role != boxroles.Serve {
		t.Fatal(*role, *known)
	}
	w.Poll(ctx)
	s.Put(ctx, "control/box-roles/box.json", []byte(`{"role":"drain"}`), "")
	w.Poll(ctx)
	r.pass(ctx, now.Add(2*time.Second))
	if s.gets != before {
		t.Fatal("index bypassed backoff")
	}
	r.apply = func(boxroles.Role, bool) error { return errors.New("application failed") }
	r.pass(ctx, now.Add(6*time.Second))
	if r.role != boxroles.Serve {
		t.Fatal("cached failed application")
	}
	r.apply = func(v boxroles.Role, ok bool) error { *role, *known = v, ok; return nil }
	r.pass(ctx, now.Add(16*time.Second))
	if *role != boxroles.Drain || !*known {
		t.Fatal(*role, *known)
	}
}

func TestAdmissionPublishedRouteAuthority(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	other := edgesTestRegistry(t)
	if err := other.Upsert(registry.Route{Host: "other.example.com", App: "other", Account: "acct", Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	claim := domains.Claim{Schema: 1, Host: "shop.example.com", Account: "acct", App: "other", Route: "other.example.com"}
	b, _ := json.Marshal(claim)
	if _, err := s.Put(ctx, domains.ClaimKey(claim.Host), b, ""); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(ctx, s, status.Box{Label: "box", GeneratedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	pub := &rolePublication{role: boxroles.Serve, admitted: true}
	ident := edgesFile{Box: "box", RoleSource: pub}
	var last []byte
	for _, admitted := range []bool{true, false, true} {
		pub.admitted = admitted
		if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(ctx, edgesFileKey("box"))
		if err != nil {
			t.Fatal(err)
		}
		var f edgesFile
		if err = json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		if !admitted && (len(f.Hosts) != 1 || !f.Hosts["shop.example.com"].Platform || f.BoxRole != boxroles.Booting || *f.Admitted || *f.Drained) {
			t.Fatalf("boot publication %s", body)
		}
		routes, complete := edgesfile.DeploymentRoutesComplete(ctx, s, time.Now())
		if !complete || !routes["shop.example.com"] {
			t.Fatal("published route lost authority", routes, complete)
		}
		if err := domains.ReconcileAliases(ctx, s, other, time.Now, routes, nil); err != nil {
			t.Fatal(err)
		}
		aliases, err := other.ListAliases()
		if err != nil || len(aliases) != 0 {
			t.Fatal("alias takeover", aliases, err)
		}
		_, ok, err := edge.FoldedHome(map[string][]byte{edgesFileKey("box"): body}, "observer", "shop.example.com")
		if err != nil || ok != admitted {
			t.Fatal("home election", ok, admitted, err)
		}
		snap, err := edgesfile.ReadSnapshot(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		won, _, err := edgesfile.ElectHomesForEveryReader(snap.Files)
		if err != nil || (won["shop.example.com"].Box != "") != admitted {
			t.Fatal("console election", won, err)
		}
	}
}

// TestFleetClaimEligibleWhileBooting (hub HA spec §3.3, published half),
// on TestAdmissionPublishedRouteAuthority's path: the hub's real writer,
// booting and not admitted, then a sender's fold of the file and the
// console's election over the same store. The fleet name is dialable to
// the hub; an ordinary tenant name on the same file is not.
func TestFleetClaimEligibleWhileBooting(t *testing.T) {
	ctx := context.Background()
	setHubEnv(t, fpTunnel, "")
	s := release.NewDirStore(t.TempDir())
	reg := fpRegistry(t)
	fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
	if err := reg.Upsert(fpPlain("plain.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(ctx, s, status.Box{Label: "hub", GeneratedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	pub := &rolePublication{role: boxroles.Booting}
	var last []byte
	if err := edgesFilePass(ctx, s, reg, edgesFile{Box: "hub", RoleSource: pub}, "203.0.113.1", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, edgesFileKey("hub"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	if f.BoxRole != boxroles.Booting || f.Admitted == nil || *f.Admitted || pub.publishedRole != boxroles.Booting {
		t.Fatalf("positive control: not a booting publication:\n%s", body)
	}
	snap, err := edgesfile.ReadSnapshot(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	won, _, err := edgesfile.ElectHomesForEveryReader(snap.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host     string
		dialable bool
	}{{fpEligible, true}, {"plain.example.com", false}} {
		box, ok, err := edge.FoldedHome(map[string][]byte{edgesFileKey("hub"): body}, "sender", c.host)
		if err != nil || ok != c.dialable || (ok && box != "hub") {
			t.Errorf("a sender folds %s to %q, %v (%v); want dialable %v:\n%s", c.host, box, ok, err, c.dialable, body)
		}
		if got := won[c.host].Box; (got == "hub") != c.dialable || (got != "" && got != "hub") {
			t.Errorf("the console elects %q for %s, want dialable %v", got, c.host, c.dialable)
		}
	}
}

func TestRoleExistingTick(t *testing.T) {
	r, s, w, role, _ := roleReaderFixture(t)
	old := armedBoxRoleReader.Swap(r)
	t.Cleanup(func() { armedBoxRoleReader.Store(old) })
	f := newFastFixture(t)
	d := f.deps(nil)
	d.store = s
	d.watch = w
	now := time.Now()
	fastTick(context.Background(), d, now)
	if s.gets != 2 || *role != boxroles.Serve {
		t.Fatal(s.gets, *role)
	}
	fastTick(context.Background(), d, now.Add(2*time.Second))
	if s.gets != 2 {
		t.Fatal("quiet tick polled roles", s.gets)
	}
}
func TestRolePublisherFreshProcess(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	pub := &rolePublication{role: boxroles.Booting}
	ident := edgesFile{Box: "box", RoleSource: pub}
	var last []byte
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last); err != nil {
		t.Fatal(err)
	}
	pub.acks = 0
	ident.RolePublishRequired = true
	// The previous process's identical booting body is not this one's ack.
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &last); err != nil || pub.acks != 1 {
		t.Fatal(err, pub.acks)
	}
}

func TestRoleWatchRecoversWithoutGenerationChange(t *testing.T) {
	r, s, w, _, known := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	r.pass(ctx, now)
	c, cancel := context.WithCancel(ctx)
	cancel()
	w.Poll(c)
	s.fail = "control/box-roles/box.json"
	r.pass(ctx, now.Add(time.Second))
	if *known {
		t.Fatal("unreadable role left starts open")
	}
	s.fail = ""
	w.Poll(ctx)
	r.pass(ctx, now.Add(6*time.Second))
	if !*known || s.gets != 6 {
		t.Fatalf("same-generation recovery stayed closed: known=%v GETs=%d", *known, s.gets)
	}
}

func TestRolePublicationSchedule(t *testing.T) {
	now := time.Now()
	p := &rolePublication{role: boxroles.Booting}
	ident := edgesFile{RoleSource: p, RolePublishRequired: true}
	state := &edgesLoopState{sched: newEdgesFileSchedule(now, func() time.Duration { return 5 * time.Minute })}
	if !state.dueWithRole(now, "registry", true, false, ident) {
		t.Fatal("startup publication waited for minute timer")
	}
	state.done(now, false)
	if state.dueWithRole(now.Add(time.Second), "registry", true, false, ident) {
		t.Fatal("startup bypassed retry backoff")
	}
	if !state.dueWithRole(now.Add(2*time.Second), "registry", true, false, ident) {
		t.Fatal("startup not retried")
	}
	state.done(now.Add(2*time.Second), true)
	ident.RolePublishRequired = false
	if state.dueWithRole(now.Add(3*time.Second), "registry", true, false, ident) {
		t.Fatal("unchanged state republished")
	}
	p.role, p.admitted = boxroles.Serve, true
	if !state.dueWithRole(now.Add(4*time.Second), "registry", true, false, ident) {
		t.Fatal("admission did not publish")
	}
	state.done(now.Add(4*time.Second), true)
	if state.dueWithRole(now.Add(5*time.Second), "registry", true, false, ident) {
		t.Fatal("admission published twice")
	}
	legacy := &edgesLoopState{sched: newEdgesFileSchedule(now, func() time.Duration { return 5 * time.Minute })}
	if legacy.dueWithRole(now, "registry", true, false, edgesFile{}) {
		t.Fatal("changed legacy first-write cadence")
	}
}

func TestRolePublisherAckIdentifiesBody(t *testing.T) {
	ctx := context.Background()
	p := &rolePublication{role: boxroles.Serve}
	s := &roleWriteFail{Store: release.NewDirStore(t.TempDir()), during: func() { p.admitted = true }}
	var last []byte
	ident := snapshotBoxRole(edgesFile{Box: "box", RoleSource: p, RolePublishRequired: true})
	now := time.Now()
	state := &edgesLoopState{sched: newEdgesFileSchedule(now, func() time.Duration { return 5 * time.Minute })}
	if !state.dueWithRole(now, "registry", true, false, ident) {
		t.Fatal("first publication not due")
	}
	if err := edgesFilePass(ctx, s, edgesTestRegistry(t), ident, "203.0.113.1", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, edgesFileKey("box"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	if f.BoxRole != boxroles.Booting || *f.Admitted {
		t.Fatal(string(body))
	}
	if p.publishedRole != f.BoxRole || p.publishedAdmitted != *f.Admitted || p.publishedDrained != *f.Drained || p.reads != 1 {
		t.Fatalf("ack=(%s,%t,%t), body=(%s,%t,%t), source reads=%d", p.publishedRole, p.publishedAdmitted, p.publishedDrained, f.BoxRole, *f.Admitted, *f.Drained, p.reads)
	}
}
func TestRoleSuccessfulReadWithUnusableWatch(t *testing.T) {
	r, s, w, role, known := roleReaderFixture(t)
	ctx := context.Background()
	now := time.Now()
	r.pass(ctx, now)
	s.Put(ctx, "control/box-roles/box.json", []byte(`{"role":"drain"}`), "")
	c, cancel := context.WithCancel(ctx)
	cancel()
	w.Poll(c)
	r.pass(ctx, now.Add(time.Second))
	if *role != boxroles.Drain || !*known {
		t.Fatalf("fresh drain discarded: %s known=%t", *role, *known)
	}
	before := s.gets
	for sec := 2; sec < 6; sec++ {
		r.pass(ctx, now.Add(time.Duration(sec)*time.Second))
	}
	if s.gets != before {
		t.Fatal("unusable watch bypassed backoff", s.gets, before)
	}
	for sec := 6; sec < 3600; sec++ {
		r.pass(ctx, now.Add(time.Duration(sec)*time.Second))
	}
	if s.gets-2 > 128 || !*known || *role != boxroles.Drain {
		t.Fatalf("unusable watch budget: gets=%d role=%s known=%t", s.gets-2, *role, *known)
	}
}

func TestRoleBackstopJitter(t *testing.T) {
	ages := map[time.Duration]bool{}
	for i := 0; i < 32; i++ {
		r, _, _, _, _ := roleReaderFixture(t)
		age := r.gate.MaxAge()
		if age < 27*time.Minute || age > 33*time.Minute {
			t.Fatalf("backstop outside jitter bounds: %s", age)
		}
		ages[age] = true
	}
	if len(ages) == 1 {
		t.Fatal("all role readers have the same backstop")
	}
}

func TestRoleUnreadableLogThrottle(t *testing.T) {
	out := captureLogBuffer(t)
	r, s, _, _, _ := roleReaderFixture(t)
	s.fail = "control/box-roles/box.json"
	now := time.Now()
	for i := 0; i < 31; i++ {
		r.pass(context.Background(), now.Add(time.Duration(i)*time.Minute))
	}
	if n := strings.Count(out.String(), "could not read the desired role."); n != 2 {
		t.Fatalf("unthrottled failure log: %d", n)
	}
	s.fail = ""
	r.pass(context.Background(), now.Add(time.Hour))
	s.fail = "control/box-roles/box.json"
	r.pass(context.Background(), now.Add(2*time.Hour))
	if n := strings.Count(out.String(), "could not read the desired role."); n != 3 {
		t.Fatalf("recovery did not reset throttle: %d", n)
	}
}
