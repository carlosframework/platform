package main

import (
	"context"
	"fmt"
)

const (
	appsSetFlagCopies  = "number of copies for each instance on different boxes in the app's fleet (default 1)"
	appsCopiesDone     = "%s: %d copies requested for each instance"
	appsCopiesMismatch = "the console did not confirm %d copies, so the change could not be verified"
)

type apiCopies struct {
	Copies int `json:"copies"`
}

func appsCopiesRun(ctx context.Context, sess *apiSession, acct apiAcct, app string, n int, message string) error {
	got, err := sess.setCopies(ctx, acct, app, n, message)
	if err != nil {
		return err
	}
	if got != n {
		return fmt.Errorf(appsCopiesMismatch, n)
	}
	fmt.Fprintf(stdout, appsCopiesDone+"\n", app, n)
	return nil
}
