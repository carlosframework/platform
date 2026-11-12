package provision

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// RecordHostDeclared reports whether any instance record in the deployment
// sits at host, under any known account and app (#447, spec §6.2 step 5:
// the placements door's declared-ownership walk). A key at the host is
// ownership whatever its body says, provisioned or not, so no record body is
// read: it lists record keys as readAllRecords does (knownAccounts, then
// listAppSubtree(..., "instances/")) and matches each key's host with
// ParseRecordKey.
//
// Strict: a failed listing, an account manifest that does not read cleanly
// or a partial app listing is an error, never "not declared". Records under
// an account with no live manifest are invisible, as they are to the
// provisioning pass that would mint their routes (ListAllRecordsStrict's
// stated blind spot), so they never become a route.
func RecordHostDeclared(ctx context.Context, s release.Store, host string) (bool, error) {
	keys, known, err := declaredRecordKeys(ctx, s)
	if err != nil {
		return false, err
	}
	for _, key := range keys {
		if _, _, h, ok := ParseRecordKey(key, known); ok && h == host {
			return true, nil
		}
	}
	return false, nil
}

// DeclaredHost is one instance record key: the host it sits at and the
// account and app the key names.
type DeclaredHost struct{ Host, Account, App string }

// RecordHostDeclaredUnder is RecordHostDeclared for a subtree: every
// instance record key whose host is suffix or ends in "."+suffix, under any
// known account and app (account subdomains, spec 2026-11-11 §4.2: the
// assignment door's walk of what already lives under a name). Ownership is
// the key's (ParseRecordKey), never the body's, so no record body is read.
// Two records at one host under different apps or accounts are both listed:
// the caller judges each.
//
// Strict exactly as RecordHostDeclared is: a failed listing, an account
// manifest that does not read cleanly or a partial app listing is an error,
// never a short list. An empty suffix is refused rather than read as "every
// host".
func RecordHostDeclaredUnder(ctx context.Context, s release.Store, suffix string) ([]DeclaredHost, error) {
	if suffix == "" {
		return nil, errors.New("provision: a record walk under no suffix")
	}
	keys, known, err := declaredRecordKeys(ctx, s)
	if err != nil {
		return nil, err
	}
	var out []DeclaredHost
	for _, key := range keys {
		acct, app, h, ok := ParseRecordKey(key, known)
		if ok && (h == suffix || strings.HasSuffix(h, "."+suffix)) {
			out = append(out, DeclaredHost{Host: h, Account: acct, App: app})
		}
	}
	return out, nil
}

// declaredRecordKeys lists every instance record key under the known
// accounts, as readAllRecords does (knownAccounts, then
// listAppSubtree(..., "instances/")), and the known set ParseRecordKey
// needs. Strict: see RecordHostDeclared.
func declaredRecordKeys(ctx context.Context, s release.Store) ([]string, map[string]bool, error) {
	known, readFailed, err := knownAccounts(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	if readFailed {
		return nil, nil, errors.New("provision: an account manifest could not be read cleanly, so the record walk is incomplete")
	}
	keys, partial, err := listAppSubtree(ctx, s, known, "instances/")
	if err != nil {
		return nil, nil, fmt.Errorf("provision: list apps: %w", err)
	}
	if partial {
		return nil, nil, errors.New("provision: an app's records could not be listed, so the record walk is incomplete")
	}
	return keys, known, nil
}
