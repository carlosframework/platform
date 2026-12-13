package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The operator directory (/fleet/accounts and /fleet/apps): every live
// account and every live app, with who owns each account and each app's
// newest deploy. SQLite only: four whole-table reads in one transaction
// (opSQLDir* in opstore.go), joined here. No bucket read, no registry, no
// remote call.

// OperatorAccountRow is one live account as the directory shows it.
type OperatorAccountRow struct {
	ID               int64
	Sqid, Name, Plan string // Plan "" when the account has no plan row
	Created          time.Time
	Owners           []string // the owners' addresses, sorted
	// Apps is the account's live apps; Deployed is those of them with a
	// promote or rollback (deployActions) on record.
	Apps, Deployed int
	// LastDeploy is the newest deploy of any of its live apps, zero when
	// none has one; LastDeployApp is that app.
	LastDeploy    time.Time
	LastDeployApp string
}

// OperatorAppRow is one live app of a live account as the directory shows
// it. LastDeploy, LastDeployBy (the audit row's actor) and LastDetail (its
// stored detail) are the app's newest promote or rollback; LastDeploy is
// zero, and the other two "", when it has none. A deploy from before the
// app's Created is not its own: it is an earlier app's of the same name,
// purged (PurgeAppRow frees the name), so it is left out.
type OperatorAppRow struct {
	AccountID              int64
	Sqid, AccountName, App string
	Created                time.Time
	// Demo: a demo instance (apps.demo_id set). Linked: a linked
	// deployment (apps.linked_link_id set). Restoring: between a restore's
	// start and its end (apps.restoring).
	Demo, Linked, Restoring  bool
	ExpiresAt                time.Time // zero = permanent
	LastDeploy               time.Time
	LastDeployBy, LastDetail string
}

// opAccountHref is the account's row on /fleet/accounts: searched for by
// its sqid, which puts it first on the first page (opExactFirst), and named
// by its anchor.
func opAccountHref(sqid string) string {
	return "/fleet/accounts?q=" + url.QueryEscape(sqid) + "#account-" + sqid
}

// Path is the account's row on /fleet/accounts (opAccountHref).
func (r OperatorAccountRow) Path() string { return opAccountHref(r.Sqid) }

// OperatorAccountDirectory is every live account, unsorted, each with its
// owners, live apps, deployed apps and newest deploy.
func (s *Store) OperatorAccountDirectory(ctx context.Context) ([]OperatorAccountRow, error) {
	accounts, _, err := s.operatorDirectory(ctx)
	return accounts, err
}

// OperatorAppDirectory is every live app of a live account, unsorted, each
// with its account and newest deploy.
func (s *Store) OperatorAppDirectory(ctx context.Context) ([]OperatorAppRow, error) {
	_, apps, err := s.operatorDirectory(ctx)
	return apps, err
}

// DeployedApps is those of refs that are live apps of a live account with a
// deploy on record, each with only what its public address depends on
// (opAppAddress): Sqid, App, Demo, Linked and LastDeploy, as
// OperatorAppDirectory has them. It looks up the apps named and no others.
func (s *Store) DeployedApps(ctx context.Context, refs []AppRef) (map[AppRef]OperatorAppRow, error) {
	pairs := make([][2]string, len(refs))
	for i, ref := range refs {
		pairs[i] = [2]string{ref.Sqid, ref.App}
	}
	asked, err := json.Marshal(pairs)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, opSQLDeployedApps, string(asked))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[AppRef]OperatorAppRow{}
	for rows.Next() {
		var r OperatorAppRow
		var demo, link string
		var at int64
		if err := rows.Scan(&r.Sqid, &r.App, &demo, &link, &at); err != nil {
			return nil, err
		}
		r.Demo, r.Linked, r.LastDeploy = demo != "", link != "", time.Unix(at, 0).UTC()
		out[AppRef{Sqid: r.Sqid, App: r.App}] = r
	}
	return out, rows.Err()
}

// opSearchMatches is whether q (non-empty) is in any of fields, ignoring
// case: the directory pages' search.
func opSearchMatches(q string, fields ...string) bool {
	needle := strings.ToLower(q)
	for _, h := range fields {
		if strings.Contains(strings.ToLower(h), needle) {
			return true
		}
	}
	return false
}

// opExactFirst moves the rows exact holds for to the front, in the order
// they had, so that a page searched for one thing by its whole name shows
// that thing first, whatever else matches and however the list is sorted.
func opExactFirst[T any](rows []T, exact func(T) bool) {
	slices.SortStableFunc(rows, func(a, b T) int {
		switch ea, eb := exact(a), exact(b); {
		case ea == eb:
			return 0
		case ea:
			return -1
		}
		return 1
	})
}

// operatorDirectory reads the directory once: every live account (as
// OperatorAccountDirectory returns it) and every live app of a live
// account, both unsorted. The four reads share one transaction, so the
// counts and the apps agree. An app whose account is not live (a
// tombstoned account's leftovers) is left out of both.
//
// Deploys are matched to apps by account and name, and a purged app's name
// can be taken again, so an app's newest deploy is its own only when it is
// no older than the app (apps.created_at, to the second). Restores and the
// apps table's rebuilds keep created_at. Only the ops account's start-up
// backfill of pre-account apps stamps them with the day it ran, so such an
// app with no deploy since shows none.
func (s *Store) operatorDirectory(ctx context.Context) ([]OperatorAccountRow, []OperatorAppRow, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback() // read only: nothing to keep

	var accounts []OperatorAccountRow
	index := map[int64]int{}
	if err := opScanRows(ctx, tx, opSQLDirAccounts, nil, func(scan func(...any) error) error {
		var a OperatorAccountRow
		var created int64
		if err := scan(&a.ID, &a.Sqid, &a.Name, &created, &a.Plan); err != nil {
			return err
		}
		a.Created = time.Unix(created, 0).UTC()
		index[a.ID] = len(accounts)
		accounts = append(accounts, a)
		return nil
	}); err != nil {
		return nil, nil, err
	}

	if err := opScanRows(ctx, tx, opSQLDirOwners, nil, func(scan func(...any) error) error {
		var id int64
		var addr string
		if err := scan(&id, &addr); err != nil {
			return err
		}
		if i, ok := index[id]; ok {
			accounts[i].Owners = append(accounts[i].Owners, addr)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}

	type appKey struct {
		account int64
		app     string
	}
	var apps []OperatorAppRow
	appIndex := map[appKey]int{}
	if err := opScanRows(ctx, tx, opSQLDirApps, nil, func(scan func(...any) error) error {
		var r OperatorAppRow
		var created, expires int64
		var by, demo, link string
		var restoring int64
		if err := scan(&r.AccountID, &r.App, &created, &by, &demo, &link, &expires, &restoring); err != nil {
			return err
		}
		i, ok := index[r.AccountID]
		if !ok {
			return nil
		}
		r.Sqid, r.AccountName = accounts[i].Sqid, accounts[i].Name
		r.Created = time.Unix(created, 0).UTC()
		r.Demo, r.Linked, r.Restoring = demo != "", link != "", restoring != 0
		if expires != 0 {
			r.ExpiresAt = time.Unix(expires, 0).UTC()
		}
		accounts[i].Apps++
		appIndex[appKey{r.AccountID, r.App}] = len(apps)
		apps = append(apps, r)
		return nil
	}); err != nil {
		return nil, nil, err
	}

	if err := opScanRows(ctx, tx, opSQLDirDeploys, nil, func(scan func(...any) error) error {
		var id, acct, at int64
		var app, by, detail string
		if err := scan(&id, &acct, &app, &by, &detail, &at); err != nil {
			return err
		}
		j, ok := appIndex[appKey{acct, app}]
		if !ok {
			return nil // a deleted app's, or a deleted account's
		}
		r := &apps[j]
		if at < r.Created.Unix() {
			return nil // an earlier app's of the same name (OperatorAppRow)
		}
		r.LastDeploy, r.LastDeployBy, r.LastDetail = time.Unix(at, 0).UTC(), by, detail
		a := &accounts[index[acct]]
		a.Deployed++
		if r.LastDeploy.After(a.LastDeploy) || (r.LastDeploy.Equal(a.LastDeploy) && r.App < a.LastDeployApp) {
			a.LastDeploy, a.LastDeployApp = r.LastDeploy, r.App
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	for i := range accounts {
		slices.Sort(accounts[i].Owners)
	}
	return accounts, apps, nil
}

// opScanRows runs query in tx (under ctx) and calls row once per result row with the
// row's Scan, stopping at the first error.
func opScanRows(ctx context.Context, tx *sql.Tx, query string, args []any, row func(scan func(...any) error) error) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}
