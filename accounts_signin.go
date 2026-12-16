package main

import (
	"context"
	"fmt"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// signinMigrateRefusal is `carlos accounts migrate`'s refusal of a record
// that carries a sign-in gate (#852, spec §4: a protected app never changes
// accounts). Copy id door.protected.
const signinMigrateRefusal = "turn the sign-in gate off first"

// refuseSigninRecords reads every record key of the plan once, before any
// destination write and in both claims modes, and refuses the plan if any
// record carries signin or cannot be decoded. The bytes it read and judged are returned for the
// snapshot (snapshotConfig), so the copy writes exactly them and never
// reads a record again: a gate turned on after this read is never copied
// under another account, and the refusal never reaches
// copyMigrationRecord's "already copied" handling.
func refuseSigninRecords(ctx context.Context, store release.Store, plan []copyOp) (map[string][]byte, error) {
	records := map[string][]byte{}
	for _, c := range plan {
		if c.pointer || !provision.IsRecordKey(c.to) {
			continue
		}
		body, _, err := store.Get(ctx, c.from)
		if err != nil {
			return nil, fmt.Errorf("accounts migrate: read %s: %w", c.from, err)
		}
		// A body no reader decodes (null included) says nothing about a gate,
		// and nothing is not "none": refuse it, as headless trash does.
		carries, err := provision.RecordCarriesSignin(body)
		if err != nil {
			return nil, fmt.Errorf("accounts migrate: could not decode %s, so a sign-in gate cannot be ruled out: %w", c.from, err) // copy: NEW
		}
		if carries {
			return nil, fmt.Errorf("accounts migrate: %s has a sign-in gate: %s", c.from, signinMigrateRefusal)
		}
		records[c.from] = body
	}
	return records, nil
}

// refuseSigninTrash is headless `carlos apps delete`'s refusal of an app
// with a sign-in gate (#852, spec §4: a protected app is never trashed).
// With no console to ask, the app's records speak for it: one carrying
// signin refuses, and so does a list or a record that cannot be read. A
// gate the console has just set, whose record is not written yet, is not
// seen here (an operator rule covers that moment); the console keeps that
// app live and unpurged all the same (settleApp, sweepTrashedApp).
func refuseSigninTrash(ctx context.Context, store release.Store, acct, app string) error {
	carries, err := provision.AppCarriesSignin(ctx, store, acct, app)
	if err != nil {
		return fmt.Errorf("could not read the records of %s/%s, so a sign-in gate cannot be ruled out: %w", acct, app, err) // copy: NEW
	}
	if carries {
		return fmt.Errorf("%s/%s has a sign-in gate: %s", acct, app, signinMigrateRefusal) // copy: NEW
	}
	return nil
}
