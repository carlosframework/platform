package console

// Platform inference: an app's inference identity dies with the app (plan 4
// Task 2, spec §6.1 and §6.2).
//
// An inference_apps row is keyed by the app's lifetime, and the key it signs
// is bound to the app's (account, name). So:
//
//   - every path that deletes an apps row and frees its name deletes the
//     app's inference_apps row in the same transaction: forgetAppTx (the
//     purge and the linked-app unlink) and ReapAccount. Three more paths
//     delete an apps row with neither (TestEveryAppsDeleteIsCovered lists
//     them); their rows become orphans, which the projection's join never
//     signs (Task 4) and inferenceDeleteOrphansContext deletes;
//   - the two store writes that change an app's (account, name) in place,
//     renameAppIn and moveApp, refuse inside their transactions while the
//     identity is held (TestNoOtherIdentityWrite pins that they are the
//     only two);
//   - CARLOS_INFERENCE is a minted var: the fleet stale report files it with
//     the console's own credentials, a team's PUT /config refuses it, and a
//     placement onto boxes with another sealing key is refused, since a
//     random secret cannot be sealed again.
//
// inference_credits and inference_accounts are never deleted here: they are
// money history, and an account in the signed object is permanent (§7).

import (
	"context"
	"database/sql"
	"errors"
)

// inferenceVar is the config var that carries an app's inference key.
const inferenceVar = "CARLOS_INFERENCE"

// The approved section C strings
// (docs/superpowers/notes/inference-console-copy.md), pinned by
// approved_inference_copy_test.go.
const (
	// c.rename_page: renameAdvice's answer to errInferenceEnabled.
	inferenceRenamePage = "Inference is on for this app, or still turning off, so it cannot be renamed. Run carlos inference disable, wait until carlos inference status shows it disabled, then rename. Enabling it again afterwards gives the app a new key."
	// c.move_page: moveAdvice's answer to errInferenceEnabled, after the
	// move page's own opening.
	inferenceMovePage = "Inference is on for this app, or still turning off, so it cannot move to another account. Run carlos inference disable, wait until carlos inference status shows it disabled, then move it. Enabling it again afterwards gives the app a new key."
	// c.err: errInferenceEnabled's text after the package prefix, which
	// the operator tool console move-app prints.
	inferenceEnabledText = "inference is enabled for this app, or its disable has not finished; run carlos inference disable and wait for it to finish first"
	// c.place_stale: appended to staleSealedRefusal when CARLOS_INFERENCE
	// is one of its values. %[1]s is the app.
	inferencePlaceStale = "CARLOS_INFERENCE cannot be sealed again: run carlos inference disable --app %[1]s, run this command again, then carlos inference enable --app %[1]s"
)

// errInferenceEnabled refuses a rename or a move to another account while
// the app's inference identity is held (inferenceIdentityHeldTx).
var errInferenceEnabled = errors.New("console: " + inferenceEnabledText)

// inferenceIdentityHeldTx reports whether the apps row (accountID, app) has
// an inference_apps row, matched by its lifetime, that is enabled or whose
// last operation has not finished (phase other than done). Such an identity
// may not change its (account, name): the key it signs is bound to them, and
// a disable still in flight has to retire the key under the name it was
// issued for.
//
// The apps row is found with no deleted_at filter (preflight F11): moveApp
// moves a trashed row too, and a trashed app keeps its inference row so a
// restore brings its key back. (account_id, app) is the apps primary key,
// so at most one row matches.
func inferenceIdentityHeldTx(ctx context.Context, tx *sql.Tx, accountID int64, app string) (bool, error) {
	var held int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps a
JOIN inference_apps ia ON ia.lifetime = a.lifetime
WHERE a.account_id = ? AND a.app = ? AND (ia.enabled <> 0 OR ia.phase <> ?)`,
		accountID, app, inferencePhaseDone).Scan(&held)
	if err != nil {
		return false, err
	}
	return held > 0, nil
}
