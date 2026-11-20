package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// File seeds on a customer-fleet box (fleet seeded create design §3.5): the
// box reads its snapshot from the deployment store through the store door,
// and reports every transition to the console's seeds door, because the
// store door refuses a fleet box's record writes (ruling 4).

// fleetSeedObjects reads fleet seed snapshots from the deployment store:
// apps/<sqid>/<app>/seeds/<host>/<id>/snapshot.db, the key the console
// wrote (design §3.3). On a bucketless fleet box the store is the store
// door's client (fleetapi), which streams.
type fleetSeedObjects struct{ s release.Store }

// Open streams the fleet snapshot of seed id. The key is built from values
// that pass the account, app and seed checks, never from anything else: a
// bad part is an error here, not a read of seeds.FleetSnapshotKey's
// "invalid" key. A store that cannot stream is refused rather than read
// whole: a seed can be gigabytes.
func (o fleetSeedObjects) Open(ctx context.Context, acct, app, host, id string) (io.ReadCloser, error) {
	if !release.ValidAccount(acct) || !release.ValidApp(app) {
		return nil, fmt.Errorf("seed %q of %s: account %q or app %q is not one", id, host, acct, app)
	}
	if err := seeds.Check(host, id); err != nil {
		return nil, fmt.Errorf("seed %q of %s: %w", id, host, err)
	}
	op, ok := o.s.(release.Opener)
	if !ok {
		return nil, errors.New("the deployment store cannot stream")
	}
	rc, _, err := op.Open(ctx, seeds.FleetSnapshotKey(acct, app, host, id))
	return rc, err
}

// fleetSeedDoorTimeout bounds one report, as the replica doors' client.
const fleetSeedDoorTimeout = 30 * time.Second

// fleetSeedDoor is the box's client of the console's seeds door:
// POST /api/fleet/seeds/<acct>/<app>/<host>/<op>, authenticated as the
// replica doors' client is (replicacoordinator.go): the tunnel bearer token
// and Carlos-Tunnel-Name <fleet>/<box>.
type fleetSeedDoor struct {
	base, fleet, box, token string
	client                  *http.Client
}

// fleetSeedDoorBody is the door's body (plan Task 15). code and held are
// sent only when set: the door refuses held with any code but
// copy-in-storage.
type fleetSeedDoorBody struct {
	ID   string `json:"id"`
	Code string `json:"code,omitempty"`
	Held string `json:"held,omitempty"`
}

// errSeedDoorNotConsole is an answer the console did not give: no
// X-Carlos-Version header, so the hub or something in front of it.
var errSeedDoorNotConsole = errors.New("fleet seeds door: the answer did not come from the console")

// report sends one transition. 200 is done. 409 is the console's record
// saying otherwise: it is logged and answers
// provision.ErrFleetSeedNotAccepted, so a caller never takes it for the
// transition applied. Asking again cannot change it, and the next pass
// decides from the record. Anything else, including an answer that is not the console's, is an error for the
// caller to retry on its next pass.
//
// It sends only the door's vocabulary (decisions D4, D12): an op, a code
// only with failed, held only with copy-in-storage. A call outside it is a
// bug here and is refused before anything is sent.
func (d fleetSeedDoor) report(ctx context.Context, acct, app, host, id, op, code, held string) error {
	if err := fleetSeedDoorRefusal(acct, app, host, id, op, code, held); err != nil {
		return err
	}
	raw, err := json.Marshal(fleetSeedDoorBody{ID: id, Code: code, Held: held})
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(d.base, "/") + "/api/fleet/seeds/" + url.PathEscape(acct) + "/" + url.PathEscape(app) + "/" + url.PathEscape(host) + "/" + op
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Carlos-Tunnel-Name", d.fleet+"/"+d.box)
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("fleet seeds door: %s %s: %w", host, op, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
	if resp.Header.Get("X-Carlos-Version") == "" {
		return fmt.Errorf("%w (%s %s, HTTP %d)", errSeedDoorNotConsole, host, op, resp.StatusCode)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusConflict:
		log.Printf("fleet seeds door: %s: seed %s %s: the console's record says otherwise (HTTP 409); the next pass decides from the record", host, id, op)
		return fmt.Errorf("fleet seeds door: %s: seed %s %s: %w", host, id, op, provision.ErrFleetSeedNotAccepted)
	}
	return fmt.Errorf("fleet seeds door: %s: seed %s %s: HTTP %d", host, id, op, resp.StatusCode)
}

// fleetSeedDoorRefusal is report's vocabulary check: nil only for a call
// the door's grammar allows.
func fleetSeedDoorRefusal(acct, app, host, id, op, code, held string) error {
	if !release.ValidAccount(acct) || !release.ValidApp(app) {
		return fmt.Errorf("fleet seeds door: account %q or app %q is not one", acct, app)
	}
	if err := seeds.Check(host, id); err != nil {
		return fmt.Errorf("fleet seeds door: seed %q of %q: %w", id, host, err)
	}
	switch op {
	case provision.FleetSeedPlaced, provision.FleetSeedRolledBack:
		if code != "" || held != "" {
			return fmt.Errorf("fleet seeds door: %s carries no code", op)
		}
		return nil
	case provision.FleetSeedFailed:
	default:
		return fmt.Errorf("fleet seeds door: %q is not an op", op)
	}
	switch code {
	case provision.SeedCodeMismatch, provision.SeedCodeNotADatabase, provision.SeedCodeCopyExists:
		if held != "" {
			return fmt.Errorf("fleet seeds door: %s carries no held", code)
		}
		return nil
	case provision.SeedCodeCopyInStorage:
		switch held {
		case provision.SeedHeldReplica, provision.SeedHeldStaging, provision.SeedHeldBoth:
			return nil
		}
		return fmt.Errorf("fleet seeds door: copy-in-storage held %q is not a place", held)
	}
	return fmt.Errorf("fleet seeds door: %q is not a reason code", code)
}

// fleetSeedWiring is what wireSeedPlacement needs to arm a customer-fleet
// box: its door client. ok is false off a fleet. err is set for a box on a
// fleet that cannot report: an identity that does not resolve, or no
// tunnel to the console. Such a box places no seed at all, since nothing
// it placed could be recorded.
func fleetSeedWiring(getenv func(string) string) (door fleetSeedDoor, ok bool, err error) {
	identity, err := resolveFleetIdentity(getenv)
	if errors.Is(err, errNotFleetBox) {
		return fleetSeedDoor{}, false, nil
	}
	if err != nil {
		return fleetSeedDoor{}, true, err
	}
	base := strings.TrimSpace(getenv("CARLOS_TUNNEL_URL"))
	token := strings.TrimSpace(getenv("CARLOS_TUNNEL_TOKEN"))
	if base == "" || token == "" {
		return fleetSeedDoor{}, true, errors.New("both CARLOS_TUNNEL_URL and CARLOS_TUNNEL_TOKEN must be set to reach the console's seeds door")
	}
	return fleetSeedDoor{base: base, fleet: identity.Fleet, box: identity.Label, token: token,
		client: &http.Client{Timeout: fleetSeedDoorTimeout}}, true, nil
}

// armFleetSeeds points a customer-fleet box's seed hooks at the door
// (design §3.5): the fleet reader, placed and failed reported to the
// console, and, when the rollback's box hooks are armed, the provision
// pass's fleet hooks. The rollback keeps requiring DeleteReplica, so it
// stays set, to a delete that refuses: a fleet box proves a seed's copies
// gone by listing and never deletes them (§3.6).
//
// The staging rule reads the bucket through eb.Mirror, which the agent
// arms before this. A fleet box without one fails every wake of an
// unplaced seed file and reports nothing, which is safe; it is logged here
// so the cause is not a mystery.
func armFleetSeeds(eb *activator.ExecBackend, h *provision.SeedHooks, door fleetSeedDoor, deploy, data release.Store, prefix string) {
	eb.Seeds = fleetSeedObjects{deploy}
	// For the wake's two reports a 409 is done: the record has moved on,
	// the wake has nothing to retry, and the door logged it. The rollback
	// (h.Fleet.Report) is handed the answer itself.
	heard := func(err error) error {
		if errors.Is(err, provision.ErrFleetSeedNotAccepted) {
			return nil
		}
		return err
	}
	eb.OnSeedPlaced = func(ctx context.Context, acct, app, host, id string) error {
		return heard(door.report(ctx, acct, app, host, id, provision.FleetSeedPlaced, "", ""))
	}
	eb.OnSeedFailed = func(ctx context.Context, acct, app, host, id, code string) error {
		return heard(door.report(ctx, acct, app, host, id, provision.FleetSeedFailed, code, ""))
	}
	if eb.Mirror == nil {
		log.Printf("agent: seed files: this fleet box has no reader for its bucket's staging prefix; no seed file can be placed here")
	}
	if h.DeleteReplica == nil {
		return
	}
	h.DeleteReplica = func(context.Context, string) error {
		return errors.New("a fleet box never deletes a replica for a seed")
	}
	h.Fleet = &provision.FleetSeedHooks{Report: door.report, ListPrefix: data.List, ReplicaPrefix: prefix}
}

// seedGetenv is box.Getenv, or the process's environment.
func seedGetenv(box seedBox) func(string) string {
	if box.Getenv != nil {
		return box.Getenv
	}
	return os.Getenv
}
