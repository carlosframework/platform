package console

// boxes.go: managed private instances (Task 10). The properties that matter,
// in the order they'd hurt if lost: a happy-path create leaves the managed
// fleet, the hashed-token fleet_box, the priced rented_box AND a real instance
// whose user-data heredoc holds the SAME plaintext token that hashes to the
// fleet_box row; the quota gate and an unknown catalog row both refuse before
// any cloud call; a re-run after a half-failure completes without duplicating
// anything; rm refuses while an app is still placed on the fleet (naming the
// blocking host) then terminates + detaches + parks; the retention reap takes
// only a fleet that is parked, expired AND fully terminated; and the quota
// override door is operator-only.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// terminateBox marks one box terminated in the store and the compute fake —
// the effect of an rm's terminate half, without the placement/HTTP ceremony, so
// the reap test can set up terminated fleets directly.
func terminateBox(t *testing.T, fx *consoleFixture, cp *compute.MemProvisioner, fleet, label string) {
	t.Helper()
	boxes, err := fx.st.ListRentedBoxes(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Fleet == fleet && b.Label == label && b.TerminatedAt == nil {
			if err := cp.TerminateBox(context.Background(), fleet, b.Region, b.CloudID); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if err := fx.st.MarkRentedBoxTerminated(fleet, label, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// boxFixture is a console wired for box rental: a compute + objstore fake, the
// fleet-bucket prefix, an https origin (the box user-data's tunnel URL must be
// https), and a one-row priced catalog. The CLI token is minted BEFORE the
// origin is swapped, since the OAuth ceremony's client_id must equal the live
// listener URL.
func boxFixture(t *testing.T, code string) (*consoleFixture, string, *compute.MemProvisioner, *objstore.MemProvisioner) {
	t.Helper()
	fx := newConsoleFixture(t)
	// The CLI issuance spawns notifyCLIIssued off the request goroutine, and it
	// reads cfg.Origin (authcli.go). We are about to WRITE cfg.Origin below, so
	// we must let that goroutine finish first or the two race — enable its
	// completion signal before the ceremony and drain it after.
	fx.srv.cliNotified = make(chan struct{}, 1)
	token := cliToken(t, fx, "paul@keymail.dev", code)
	select {
	case <-fx.srv.cliNotified:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the CLI-issued notification goroutine to finish")
	}
	cp := compute.NewMemProvisioner()
	op := objstore.NewMemProvisioner("eu-west-1")
	fx.srv.cfg.Compute = cp
	fx.srv.cfg.StoreProvisioner = op
	fx.srv.cfg.ComputeBucketPrefix = "carlos-fleet"
	// The box user-data's tunnel URL is cfg.Origin, which must be https — the
	// fixture's listener URL is http, so it is swapped here, once, AFTER the
	// only concurrent reader (above) has finished and BEFORE any provision walk
	// (the sole remaining reader) runs.
	fx.srv.cfg.Origin = "https://edge.example.com"
	seedBoxCatalog(t, fx)
	return fx, token, cp, op
}

func seedBoxCatalog(t *testing.T, fx *consoleFixture) {
	t.Helper()
	cat := &release.Catalog{Rows: []release.CatalogRow{{
		Provider: "aws", Region: "eu-west-1", InstanceType: "t4g.small",
		Arch: "arm64", HourlyUSD: 0.0123, AMI: "ami-abc123", RootGB: 20,
	}}}
	if err := release.SetCatalog(context.Background(), fx.rel, fx.priv, cat, "op@keymail.dev"); err != nil {
		t.Fatal(err)
	}
}

// rawPOSTStatus POSTs a JSON body and returns just the status, tolerating a
// non-JSON body (a bare http.NotFound writes plain text).
func rawPOSTStatus(t *testing.T, u, body, bearer string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// envValue pulls one host.env line's value out of a rendered user-data script.
func envValue(userData, key string) string {
	for _, line := range strings.Split(userData, "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}
	return ""
}

func TestProvisionBoxesHappyPath(t *testing.T) {
	fx, _, cp, op := boxFixture(t, "code-boxes-happy")
	acct := fixtureAccount(fx)
	ctx := context.Background()

	out, status, msg := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "myfleet", "eu-west-1", "t4g.small", 1)
	if status != 0 {
		t.Fatalf("provision = %d %q, want 0", status, msg)
	}
	if len(out.Provisioned) != 1 {
		t.Fatalf("provisioned %d boxes, want 1", len(out.Provisioned))
	}
	rb := out.Provisioned[0]
	if rb.HourlyUSD != 0.0123 {
		t.Fatalf("captured rate %v, want 0.0123 (the catalog row)", rb.HourlyUSD)
	}
	if rb.CloudID == "" || rb.Region != "eu-west-1" || rb.InstanceType != "t4g.small" {
		t.Fatalf("rented box malformed: %+v", rb)
	}

	// Managed fleet row.
	reg := openTestReg(t, fx)
	f, err := reg.GetFleet("myfleet")
	if err != nil || f == nil {
		t.Fatalf("get fleet: %v (nil=%v)", err, f == nil)
	}
	if !f.Managed || f.Account != fx.sqid || f.Bucket != "carlos-fleet-myfleet" {
		t.Fatalf("fleet row = %+v, want managed, account %s, bucket carlos-fleet-myfleet", f, fx.sqid)
	}

	// fleet_box row carries a 64-hex token hash, never a plaintext.
	fb, err := findFleetBox(reg, "myfleet", "b1")
	if err != nil || fb == nil {
		t.Fatalf("find fleet box: %v (nil=%v)", err, fb == nil)
	}
	if fb.Status != "active" || len(fb.TokenHash) != 64 {
		t.Fatalf("fleet box = %+v, want active + 64-hex hash", fb)
	}

	// rented box recorded.
	boxes, err := fx.st.ListRentedBoxes(fx.sqid)
	if err != nil || len(boxes) != 1 {
		t.Fatalf("rented boxes: %v (n=%d), want 1", err, len(boxes))
	}

	// The instance carries user-data whose heredoc token hashes to the row.
	mb := cp.Boxes["myfleet/b1"]
	if mb == nil {
		t.Fatalf("no instance launched for myfleet/b1; have %v", cp.Boxes)
	}
	token := envValue(mb.UserData, "CARLOS_TUNNEL_TOKEN")
	if token == "" {
		t.Fatalf("user-data carries no CARLOS_TUNNEL_TOKEN:\n%s", mb.UserData)
	}
	if hashToken(token) != fb.TokenHash {
		t.Fatalf("user-data token does not hash to the fleet_box row:\n token %s\n hash(token) %s\n row hash %s",
			token, hashToken(token), fb.TokenHash)
	}
	if !strings.Contains(mb.UserData, "CARLOS_FLEET=myfleet") ||
		!strings.Contains(mb.UserData, "CARLOS_HIBERNATE_BUCKET=carlos-fleet-myfleet") {
		t.Fatalf("user-data missing fleet/bucket wiring:\n%s", mb.UserData)
	}

	// Bucket was hardened by EnsureBucket (the objstore change) — the fake just
	// records the bucket exists.
	if _, ok := op.Buckets["carlos-fleet-myfleet"]; !ok {
		t.Fatalf("data bucket not created; have %v", op.Buckets)
	}
}

func TestProvisionBoxesQuotaRefusal(t *testing.T) {
	fx, _, cp, _ := boxFixture(t, "code-boxes-quota")
	acct := fixtureAccount(fx)
	if err := fx.st.SetBoxQuota(fx.sqid, 1); err != nil {
		t.Fatal(err)
	}
	_, status, _ := fx.srv.provisionBoxes(context.Background(), acct, "paul@keymail.dev", "myfleet", "eu-west-1", "t4g.small", 2)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("quota refusal = %d, want 413", status)
	}
	if len(cp.Boxes) != 0 {
		t.Fatalf("quota refusal launched %d boxes, want 0", len(cp.Boxes))
	}
}

func TestProvisionBoxesUnknownCatalogRow(t *testing.T) {
	fx, _, cp, _ := boxFixture(t, "code-boxes-catalog")
	acct := fixtureAccount(fx)
	_, status, _ := fx.srv.provisionBoxes(context.Background(), acct, "paul@keymail.dev", "myfleet", "us-east-1", "m5.large", 1)
	if status != http.StatusNotFound {
		t.Fatalf("unknown catalog row = %d, want 404", status)
	}
	if len(cp.Boxes) != 0 {
		t.Fatalf("unknown catalog row launched %d boxes, want 0", len(cp.Boxes))
	}
}

// A half-failure after the fleet + before the box row must re-run cleanly,
// leaving exactly one of everything — never a duplicate.
func TestProvisionBoxesHalfFailureReRun(t *testing.T) {
	fx, _, cp, op := boxFixture(t, "code-boxes-halffail")
	acct := fixtureAccount(fx)
	ctx := context.Background()

	op.FailNext["EnsureBucket"] = errors.New("bucket boom")
	if _, status, _ := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "myfleet", "eu-west-1", "t4g.small", 1); status != http.StatusBadGateway {
		t.Fatalf("first (failing) run = %d, want 502", status)
	}
	// Nothing downstream of the failure exists yet.
	if boxes, _ := fx.st.ListRentedBoxes(fx.sqid); len(boxes) != 0 {
		t.Fatalf("failed run left %d rented boxes, want 0", len(boxes))
	}
	reg := openTestReg(t, fx)
	if fbs, _ := reg.ListFleetBoxes("myfleet"); len(fbs) != 0 {
		t.Fatalf("failed run left %d fleet boxes, want 0", len(fbs))
	}
	// But the managed fleet WAS created (before the failing step) — the re-run
	// must tolerate that.
	if f, _ := reg.GetFleet("myfleet"); f == nil || !f.Managed {
		t.Fatalf("managed fleet not created before the failure")
	}

	// Re-run (FailNext was one-shot): completes, no duplication.
	out, status, msg := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "myfleet", "eu-west-1", "t4g.small", 1)
	if status != 0 {
		t.Fatalf("re-run = %d %q, want 0", status, msg)
	}
	if len(out.Provisioned) != 1 {
		t.Fatalf("re-run provisioned %d, want 1", len(out.Provisioned))
	}
	if boxes, _ := fx.st.ListRentedBoxes(fx.sqid); len(boxes) != 1 {
		t.Fatalf("after re-run: %d rented boxes, want 1 (no duplication)", len(boxes))
	}
	if fbs, _ := reg.ListFleetBoxes("myfleet"); len(fbs) != 1 {
		t.Fatalf("after re-run: %d fleet boxes, want 1", len(fbs))
	}
	if len(cp.Boxes) != 1 {
		t.Fatalf("after re-run: %d instances, want 1", len(cp.Boxes))
	}
}

// rm refuses while an app is still placed on the fleet — naming the blocking
// host — then terminates, stamps TerminatedAt, detaches the channel and parks
// the bucket.
func TestBoxRmPlacementThenSucceeds(t *testing.T) {
	fx, token, cp, _ := boxFixture(t, "code-boxes-rm")
	acct := fixtureAccount(fx)
	ctx := context.Background()

	if _, status, msg := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "myfleet", "eu-west-1", "t4g.small", 1); status != 0 {
		t.Fatalf("provision = %d %q", status, msg)
	}

	reg := openTestReg(t, fx)
	if err := reg.Upsert(registry.Route{
		Host: "app.example.dev", Kind: "instance", App: "kass", Account: fx.sqid,
		Region: registry.PlacementTarget("myfleet"),
	}); err != nil {
		t.Fatal(err)
	}

	rmURL := fx.ts.URL + "/api/cli/boxes/" + fx.sqid + "/myfleet/b1/rm"
	st, body := postJSON(t, rmURL, map[string]any{}, token)
	if st != http.StatusConflict {
		t.Fatalf("rm with placement = %d %v, want 409", st, body)
	}
	if !strings.Contains(str(t, body, "error"), "app.example.dev") {
		t.Fatalf("409 must name the blocking host, got %q", str(t, body, "error"))
	}

	// Clear the placement, then rm succeeds.
	if err := reg.SetPlacement("app.example.dev", ""); err != nil {
		t.Fatal(err)
	}
	st, body = postJSON(t, rmURL, map[string]any{}, token)
	if st != http.StatusOK {
		t.Fatalf("rm after clearing placement = %d %v, want 200", st, body)
	}
	if term, _ := body["terminated"].(bool); !term {
		t.Fatalf("rm response terminated=%v, want true", body["terminated"])
	}

	boxes, _ := fx.st.ListRentedBoxes(fx.sqid)
	if len(boxes) != 1 || boxes[0].TerminatedAt == nil {
		t.Fatalf("rented box not stamped terminated: %+v", boxes)
	}
	fb, _ := findFleetBox(reg, "myfleet", "b1")
	if fb == nil || fb.Status != "detached" {
		t.Fatalf("fleet box status = %+v, want detached", fb)
	}
	if mb := cp.Boxes["myfleet/b1"]; mb == nil || mb.State != "terminated" {
		t.Fatalf("instance not terminated: %+v", mb)
	}
	if _, _, err := fx.rel.Get(ctx, "fleets/myfleet/retire.json"); err != nil {
		t.Fatalf("retire marker not written: %v", err)
	}
}

// The retention reap takes a fleet only when it is parked, expired AND every
// box is terminated.
func TestReapRetiredFleets(t *testing.T) {
	fx, _, cp, op := boxFixture(t, "code-boxes-reap")
	acct := fixtureAccount(fx)
	ctx := context.Background()

	// Fleet A: live box, parked long ago — must NEVER be reaped.
	if _, status, _ := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "livefleet", "eu-west-1", "t4g.small", 1); status != 0 {
		t.Fatalf("provision livefleet = %d", status)
	}
	fx.srv.writeRetireMarker(ctx, "livefleet", "eu-west-1", time.Now().Add(-2*boxParkTTL))

	// Fleet B: box terminated, parked but NOT yet expired — untouched this pass.
	if _, status, _ := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "youngfleet", "eu-west-1", "t4g.small", 1); status != 0 {
		t.Fatalf("provision youngfleet = %d", status)
	}
	terminateBox(t, fx, cp, "youngfleet", "b1")
	fx.srv.writeRetireMarker(ctx, "youngfleet", "eu-west-1", time.Now()) // reap_after = now+720h, not expired

	// Fleet C: box terminated, parked and expired — MUST be reaped.
	if _, status, _ := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "deadfleet", "eu-west-1", "t4g.small", 1); status != 0 {
		t.Fatalf("provision deadfleet = %d", status)
	}
	terminateBox(t, fx, cp, "deadfleet", "b1")
	fx.srv.writeRetireMarker(ctx, "deadfleet", "eu-west-1", time.Now().Add(-2*boxParkTTL))

	if err := fx.srv.reapRetiredFleets(ctx, time.Now()); err != nil {
		t.Fatalf("reap: %v", err)
	}

	// livefleet: bucket + profile still there.
	if _, ok := op.Buckets["carlos-fleet-livefleet"]; !ok {
		t.Fatalf("livefleet bucket reaped despite a live box")
	}
	if _, ok := cp.Profiles["livefleet"]; !ok {
		t.Fatalf("livefleet profile reaped despite a live box")
	}
	// youngfleet: parked but not expired — untouched.
	if _, ok := op.Buckets["carlos-fleet-youngfleet"]; !ok {
		t.Fatalf("youngfleet bucket reaped before expiry")
	}
	// deadfleet: gone.
	if _, ok := op.Buckets["carlos-fleet-deadfleet"]; ok {
		t.Fatalf("deadfleet bucket NOT reaped")
	}
	if _, ok := cp.Profiles["deadfleet"]; ok {
		t.Fatalf("deadfleet profile NOT reaped")
	}
	if _, _, err := fx.rel.Get(ctx, "fleets/deadfleet/retire.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deadfleet retire marker not deleted after reap: %v", err)
	}
}

// The quota override door is operator-only: a non-operator gets the
// byte-identical 404, an operator sets the quota (and it takes effect).
func TestBoxQuotaDoorOperatorOnly(t *testing.T) {
	fx, token, _, _ := boxFixture(t, "code-boxes-quotadoor")
	quotaURL := fx.ts.URL + "/api/cli/boxes/" + fx.sqid + "/quota"

	// paul is not an operator yet → bare 404 (a plain-text body, not JSON —
	// role existence must never be probeable), so this uses a raw request.
	if st := rawPOSTStatus(t, quotaURL, `{"quota":5}`, token); st != http.StatusNotFound {
		t.Fatalf("non-operator quota door = %d, want 404", st)
	}

	// Make paul an operator → the door works and the override lands.
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if st, body := postJSON(t, quotaURL, map[string]any{"quota": 5}, token); st != http.StatusOK {
		t.Fatalf("operator quota door = %d %v, want 200", st, body)
	}
	if q := fx.st.BoxQuota(fx.sqid); q != 5 {
		t.Fatalf("quota override = %d, want 5", q)
	}
}

// Two concurrent create walks for the SAME account/fleet must serialize: with
// quota 1, exactly one wins and one is refused 413 — never both spending
// against a stale active=0 read (the double-launch this exists to prevent).
// The per-account lock also proves EnsureBox ran exactly once.
func TestProvisionBoxesConcurrentSameAccountSerializes(t *testing.T) {
	fx, _, cp, _ := boxFixture(t, "code-boxes-concurrent")
	acct := fixtureAccount(fx)
	if err := fx.st.SetBoxQuota(fx.sqid, 1); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	statuses := make([]int, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, status, _ := fx.srv.provisionBoxes(context.Background(), acct, "paul@keymail.dev", "myfleet", "eu-west-1", "t4g.small", 1)
			statuses[i] = status
		}(i)
	}
	close(start)
	wg.Wait()

	ok, refused := 0, 0
	for _, st := range statuses {
		switch st {
		case 0:
			ok++
		case http.StatusRequestEntityTooLarge:
			refused++
		default:
			t.Fatalf("unexpected walk status %d", st)
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("concurrent walks: %d ok, %d refused; want exactly 1 each (quota not enforced atomically)", ok, refused)
	}
	live := 0
	boxes, _ := fx.st.ListRentedBoxes(fx.sqid)
	for _, b := range boxes {
		if b.TerminatedAt == nil {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("live rented boxes = %d, want exactly 1 (quota exceeded under the race)", live)
	}
	if cp.EnsureBoxCalls != 1 {
		t.Fatalf("EnsureBox ran %d times, want exactly 1", cp.EnsureBoxCalls)
	}
}

// The reap refuses a fleet that still has a live instance the ledger cannot see
// (a CreateRentedBox that failed and was never repaired): the defensive
// ListBoxes sweep finds it, so bucket + profile survive and nothing is
// terminated blindly.
func TestReapRefusesStoreInvisibleLiveInstance(t *testing.T) {
	fx, _, cp, op := boxFixture(t, "code-boxes-invisible")
	acct := fixtureAccount(fx)
	ctx := context.Background()

	if _, status, _ := fx.srv.provisionBoxes(ctx, acct, "paul@keymail.dev", "ghostfleet", "eu-west-1", "t4g.small", 1); status != 0 {
		t.Fatalf("provision ghostfleet = %d", status)
	}
	// Simulate the stranded state: the ledger row is gone (marked terminated),
	// but the cloud instance is still live — exactly a CreateRentedBox that
	// never landed. MarkRentedBoxTerminated stamps the row; the fake instance is
	// left running (we do NOT call cp.TerminateBox).
	if err := fx.st.MarkRentedBoxTerminated("ghostfleet", "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.srv.writeRetireMarker(ctx, "ghostfleet", "eu-west-1", time.Now().Add(-2*boxParkTTL))

	if err := fx.srv.reapRetiredFleets(ctx, time.Now()); err != nil {
		t.Fatalf("reap: %v", err)
	}

	if _, ok := op.Buckets["carlos-fleet-ghostfleet"]; !ok {
		t.Fatalf("bucket reaped despite a live cloud instance the ledger could not see")
	}
	if _, ok := cp.Profiles["ghostfleet"]; !ok {
		t.Fatalf("profile reaped despite a live cloud instance")
	}
	if mb := cp.Boxes["ghostfleet/b1"]; mb == nil || mb.State == "terminated" {
		t.Fatalf("reap must not terminate the instance blindly: %+v", mb)
	}
	// The marker survives so a later pass re-checks.
	if _, _, err := fx.rel.Get(ctx, "fleets/ghostfleet/retire.json"); err != nil {
		t.Fatalf("retire marker deleted despite refused reap: %v", err)
	}
}
