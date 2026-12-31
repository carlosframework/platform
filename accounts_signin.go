package main

import (
	"context"
	"fmt"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// signinTrashRefusal ends the refusal of an app with a sign-in gate (#852,
// spec §4). Copy id door.protected.
const signinTrashRefusal = "turn the sign-in gate off first"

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
		return fmt.Errorf("%s/%s has a sign-in gate: %s", acct, app, signinTrashRefusal) // copy: NEW
	}
	return nil
}
