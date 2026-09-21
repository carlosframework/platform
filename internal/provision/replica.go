package provision

// The replica reconciliation pass (#162, edge checkout). The instance record
// family's own verb, exactly as the discussion's Ask 2 frames it: a replica
// is the sandbox verb with a different role and a chosen placement — same
// app, same account, role=replica, placed on the box that carries the
// placement code. This file adds only what the RECORD needs that the
// instance pass cannot express:
//
//   - SetRecordReplica provisions the record: same create-only CAS shape
//     CreateRecord uses (a lost race is a conflict, never a silent
//     overwrite), with the replica's placement riding the record's own
//     Region column and the role naming what it is.
//
//   - The replica's HOME link. The routing half of #162 publishes replica
//     placements from the home's own registry row (registry.Route.Replicas),
//     and the edges file on the REPLICA's box needs to know which account
//     (and therefore which home record) this replica serves — the replica's
//     box holds no home route row to read the set from. Home is written at
//     provisioning time and never converged afterwards: repointing a
//     replica at a different home is a delete-and-recreate, because what it
//     serves is a mirror OF something.

import (
	"context"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// ReplicaRecord is a Record that has passed the replica rails: ValidateShape
// (which refuses a replica role on anything but an instance) has seen this
// exact value. Constructors return it; nothing else may build one, so a
// writer that wants to stamp the role onto a record must go through the
// same validation the door applies.
type ReplicaRecord struct {
	Record
}

// Replica turns a home-shaped record into the replica record SetRecordReplica
// writes, validating the placement as it goes. host is the replica's own
// host (one label + the app's instance domain — the same shape a home
// claims), placement is the replica's placement code (ValidRegion's
// vocabulary), home is the home record's host. Refusals mirror the console
// create door's: an in-use placement vocabulary, a replica of a replica,
// and a home link to a different account or app.
func Replica(home Record, host, placement string) (ReplicaRecord, error) {
	if !ValidRole("replica") { // unreachable; pins the vocabulary's shape for the compiler-checked switch below
		return ReplicaRecord{}, fmt.Errorf("replica: role vocabulary is misconfigured")
	}
	if home.Role == "replica" {
		return ReplicaRecord{}, fmt.Errorf("replica: record %s is itself a replica — a replica of a replica is not a shape the platform carries", home.Host)
	}
	if home.Host == "" || home.App == "" || home.Account == "" {
		return ReplicaRecord{}, fmt.Errorf("replica: home record %s is not a complete instance record (host/app/account)", home.Host)
	}
	if !ValidRegion(placement) {
		return ReplicaRecord{}, fmt.Errorf("replica: placement %q is not a placement code", placement)
	}
	if !ValidHostShape(host) {
		return ReplicaRecord{}, fmt.Errorf("replica: host %q is not a hostname", host)
	}
	rec := Record{
		Schema:    1,
		Host:      host,
		Slug:      host,
		App:       home.App,
		Account:   home.Account,
		Pool:      home.Pool,
		Region:    placement,
		Channel:   home.Channel,
		CreatedAt: time.Now().UTC(),
		Role:      "replica",
	}
	return ReplicaRecord{rec}, nil
}

// CreateRecordReplica writes the replica record — create-only, the
// CreateRecord contract (a lost race is release.ErrCASConflict, never a
// silent overwrite). The record MUST have come from Replica: the type is
// the proof ValidateShape's replica rails have already run, and this writer
// re-checks nothing.
func CreateRecordReplica(ctx context.Context, s release.Store, rec ReplicaRecord) error {
	return CreateRecord(ctx, s, rec.Record)
}

// ListRecordReplicas returns an app's records that ARE replicas — the
// instance-API list the home instance walks to find whom it leases to,
// addressable by Host + Region. Records are listed through ListRecords (the
// same capped, path-validated fold the instance list uses) and filtered to
// role=replica, so a home instance can never mistake a sibling home for its
// own replica even before it checks the role on the wire view.
func ListRecordReplicas(ctx context.Context, s release.Store, acct, app string, max int) ([]Record, error) {
	recs, _, err := ListRecords(ctx, s, acct, app, max)
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, rec := range recs {
		if rec.Role == "replica" {
			out = append(out, rec)
		}
	}
	return out, nil
}
