package console

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestSigninPathMapTargetsOneLookup: a map of 10,000 prefixes, to one host or
// to as many, beside a table of 2,000 gates: one statement each time,
// through the host index, in well under a second, and a protected target
// among them still refused.
func TestSigninPathMapTargetsOneLookup(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	tx, err := fx.st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, 'a', ?, 'off', 2, 'g', 1, 'p', 1)`, 1000+i, fmt.Sprintf("a.s%d.%s", i, fx.appsDomain)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var lookups atomic.Int64
	signinHostLookupHook = func() { lookups.Add(1) }
	t.Cleanup(func() { signinHostLookupHook = nil })
	h, unhold := fx.srv.holdSigninShape()
	defer unhold()
	same := make([]string, 10000)
	distinct := make([]string, 10000)
	for i := range same {
		same[i] = "open." + fx.appsDomain
		distinct[i] = fmt.Sprintf("open%d.%s", i, fx.appsDomain)
	}
	for _, c := range []struct {
		name    string
		targets []string
		refused bool
	}{
		{"one ungated host", same, false},
		{"10,000 ungated hosts", distinct, false},
		{"a protected host among them", append(slices.Clone(distinct), "A.S7."+strings.ToUpper(fx.appsDomain)+"."), true},
	} {
		lookups.Store(0)
		start := time.Now()
		ref := fx.srv.refuseIfSigninTargetsProtected(ctx, h, c.targets)
		took := time.Since(start)
		if (ref != nil) != c.refused || c.refused && ref.Status != 409 {
			t.Errorf("%s: %+v", c.name, ref)
		}
		if n := lookups.Load(); n != 1 || took > time.Second {
			t.Errorf("%s: %d lookups in %v", c.name, n, took)
		}
	}
	rows, err := fx.st.db.Query(`EXPLAIN QUERY PLAN SELECT 1 FROM signin_gates WHERE host IN (SELECT value FROM json_each('["x"]'))`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if !strings.Contains(strings.Join(plan, "; "), "signin_gates_host") {
		t.Errorf("the lookup does not use the host index: %v", plan)
	}
}
