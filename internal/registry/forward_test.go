package registry

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// forwardFields is every persisted field of Route, the embedded
// ClaimOwnership's included, by name: the fields a forward row's shape must
// class (spec §4.2). A field tagged json:"-" is not persisted.
func forwardFields(t *testing.T) []string {
	t.Helper()
	var out []string
	var walk func(rt reflect.Type)
	walk = func(rt reflect.Type) {
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if f.Anonymous {
				walk(f.Type)
				continue
			}
			if f.Tag.Get("json") == "-" {
				continue
			}
			out = append(out, f.Name)
		}
	}
	walk(reflect.TypeOf(Route{}))
	return out
}

// setNonZero sets the named field of rt to a non-zero value of its type.
func setNonZero(t *testing.T, rt *Route, field string) {
	t.Helper()
	v := reflect.ValueOf(rt).Elem().FieldByName(field)
	if !v.IsValid() {
		t.Fatalf("Route has no field %s", field)
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint64:
		v.SetUint(1)
	default:
		t.Fatalf("field %s: no non-zero value for kind %s", field, v.Kind())
	}
}

// validForward is a forward row as the forward phase would declare it.
func validForward(host, fleet string) Route {
	return Route{
		Host:        host,
		Kind:        KindForward,
		Slug:        "shop",
		App:         "shop",
		Account:     "bah",
		Region:      PlacementTarget(fleet),
		Channel:     "beta",
		RateLimit:   `{"rps":5}`,
		Status:      "ready",
		Provisioned: true,
	}
}

// TestForwardShapeClassesEveryField: every persisted field of Route is in
// exactly one class, and every class entry is a field (spec §8 test 1).
func TestForwardShapeClassesEveryField(t *testing.T) {
	fields := forwardFields(t)
	seen := map[string]bool{}
	for _, f := range fields {
		seen[f] = true
		class, ok := forwardShape[f]
		if !ok {
			t.Errorf("Route field %s is in no forward-row class (forwardShape)", f)
			continue
		}
		switch class {
		case "declared", "binding", "observational", "forbidden":
		default:
			t.Errorf("forwardShape[%s] = %q, not a class", f, class)
		}
	}
	for f := range forwardShape {
		if !seen[f] {
			t.Errorf("forwardShape names %s, which is not a persisted Route field", f)
		}
	}
	if _, ok := forwardShape["WakeIncarnation"]; ok {
		t.Error("forwardShape lists WakeIncarnation, which is not persisted")
	}
	// Managed fleets 1b, rule 3: the label is the record's, declared by
	// PutForward; FleetBox stays the binding class (the label's copy on a
	// labelled row, SetFleetBoxIf's on an unlabelled one).
	if c := forwardShape["FleetLabel"]; c != "declared" {
		t.Errorf("forwardShape[FleetLabel] = %q, want declared", c)
	}
	if c := forwardShape["FleetBox"]; c != "binding" {
		t.Errorf("forwardShape[FleetBox] = %q, want binding", c)
	}
}

// TestForwardForbiddenMatchesTheTable: ForwardForbidden is the forbidden
// class exactly, each field once, and each entry's Column and Type are the
// routes table's own (PRAGMA table_info). With the kept columns
// (forwardKept, the production list PutForward's conflict arm is built from)
// it covers every column of routes, the ClaimOwnership ones included, so a
// column a migration adds later fails here until it is classed.
func TestForwardForbiddenMatchesTheTable(t *testing.T) {
	reg := openTestRegistry(t)
	rows, err := reg.sql.Query(`SELECT name, type FROM pragma_table_info('routes')`)
	if err != nil {
		t.Fatal(err)
	}
	table := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		table[name] = typ
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for _, c := range []string{"claim_incarnation", "claim_stamp", "claim_owner", "claim_row_id"} {
		if _, ok := table[c]; !ok {
			t.Fatalf("routes has no %s column: the ClaimOwnership columns are not where this test expects", c)
		}
	}

	var forbidden []string
	for f, class := range forwardShape {
		if class == "forbidden" {
			forbidden = append(forbidden, f)
		}
	}
	sort.Strings(forbidden)
	var listed []string
	byField := map[string]int{}
	columns := map[string]string{}
	for _, c := range ForwardForbidden {
		listed = append(listed, c.Field)
		byField[c.Field]++
		if prev, ok := columns[c.Column]; ok {
			t.Errorf("column %s is listed for both %s and %s", c.Column, prev, c.Field)
		}
		columns[c.Column] = c.Field
		typ, ok := table[c.Column]
		if !ok {
			t.Errorf("ForwardForbidden %s: routes has no column %s", c.Field, c.Column)
			continue
		}
		if typ != c.Type {
			t.Errorf("ForwardForbidden %s: column %s is %s in routes, listed %s", c.Field, c.Column, typ, c.Type)
		}
		if forwardShape[c.Field] != "forbidden" {
			t.Errorf("ForwardForbidden lists %s, whose class is %q", c.Field, forwardShape[c.Field])
		}
	}
	for f, n := range byField {
		if n != 1 {
			t.Errorf("ForwardForbidden lists %s %d times", f, n)
		}
	}
	sort.Strings(listed)
	if !reflect.DeepEqual(listed, forbidden) {
		t.Errorf("ForwardForbidden fields = %v\nforbidden class      = %v", listed, forbidden)
	}

	kept := map[string]bool{}
	for _, k := range forwardKept {
		f, col := k.Field, k.Column
		if kept[f] {
			t.Errorf("forwardKept lists %s twice", f)
		}
		kept[f] = true
		if forwardShape[f] == "forbidden" || forwardShape[f] == "" {
			t.Errorf("kept column %s: field %s has class %q", col, f, forwardShape[f])
		}
		if prev, ok := columns[col]; ok {
			t.Errorf("column %s is both kept (%s) and forbidden or kept again (%s)", col, f, prev)
		}
		columns[col] = f
	}
	for f, class := range forwardShape {
		if class != "forbidden" && !kept[f] {
			t.Errorf("field %s (%s) has no entry in forwardKept", f, class)
		}
	}
	for col := range table {
		if _, ok := columns[col]; !ok {
			t.Errorf("routes column %s is classed by no field: class it in forwardShape and ForwardForbidden", col)
		}
	}
	for col, f := range columns {
		if _, ok := table[col]; !ok {
			t.Errorf("field %s names column %s, which routes does not have", f, col)
		}
	}
}

// TestPutForwardSetsEveryColumnButHost reads putForwardSQL's conflict arm
// back against PRAGMA table_info(routes) (deferred minor, Task 2): it
// assigns every column except host (the conflict target) exactly once, so
// a column the arm forgets cannot keep a stale value through a put. Each
// kept column's value follows its class: declared ones from the call
// (excluded.*) except created_at, observational ones and created_at from
// the stored row (routes.*), fleet_box cleared when the region moves.
func TestPutForwardSetsEveryColumnButHost(t *testing.T) {
	reg := openTestRegistry(t)
	rows, err := reg.sql.Query(`SELECT name FROM pragma_table_info('routes')`)
	if err != nil {
		t.Fatal(err)
	}
	var table []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if name != "host" {
			table = append(table, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	sort.Strings(table)

	_, arm, ok := strings.Cut(putForwardSQL, "DO UPDATE SET")
	if !ok {
		t.Fatalf("putForwardSQL has no conflict arm:\n%s", putForwardSQL)
	}
	arm, _, ok = strings.Cut(arm, "\nWHERE ")
	if !ok {
		t.Fatalf("putForwardSQL's conflict arm has no WHERE:\n%s", putForwardSQL)
	}
	set := map[string]string{}
	var assigned []string
	for _, a := range strings.Split(arm, ",\n") {
		col, val, ok := strings.Cut(strings.TrimSpace(a), " = ")
		if !ok {
			t.Fatalf("conflict-arm assignment %q has no ' = '", a)
		}
		if _, dup := set[col]; dup {
			t.Errorf("the conflict arm assigns %s twice", col)
		}
		set[col] = val
		assigned = append(assigned, col)
	}
	sort.Strings(assigned)
	if !reflect.DeepEqual(assigned, table) {
		t.Errorf("conflict arm assigns %v\nroutes columns but host %v", assigned, table)
	}

	for _, k := range forwardKept {
		want := ""
		switch {
		case k.Column == "host":
			if _, ok := set["host"]; ok {
				t.Error("the conflict arm assigns host, the conflict target")
			}
			continue
		case k.Column == "created_at", forwardShape[k.Field] == "observational":
			want = "routes." + k.Column
		case forwardShape[k.Field] == "declared":
			want = "excluded." + k.Column
		case k.Column == "fleet_box":
			// Replica sets clear the single-box binding. Otherwise use the
			// declared label, or retain the binding only in the same region.
			want = "CASE WHEN excluded.fleet_boxes <> '' THEN '' WHEN excluded.fleet_label <> '' THEN excluded.fleet_label" +
				" WHEN routes.region = excluded.region THEN routes.fleet_box ELSE '' END"
		}
		if set[k.Column] != want {
			t.Errorf("conflict arm sets %s = %q, want %q (class %s)", k.Column, set[k.Column], want, forwardShape[k.Field])
		}
	}
	for _, c := range ForwardForbidden {
		want := "''"
		if c.Type == "INTEGER" {
			want = "0"
		}
		if set[c.Column] != want {
			t.Errorf("conflict arm sets forbidden %s = %q, want %s", c.Column, set[c.Column], want)
		}
	}
}

// TestPutForwardRefusesWhatIsNotAForwardRow: a call that is not a forward
// row, has no host, or is not placed on a fleet is ErrNotForward and writes
// nothing (deferred minor, Task 2; spec §4.4 refuses serving such a row, so
// this is defence in depth). Locally, through the remote client, and as a
// raw request on the remote transport (Astra followups R1 P2-1): the
// client refuses before it calls, so only the raw request reaches the
// worker's own refusal and shows the sentinel survives the transport
// (remoteErrors).
func TestPutForwardRefusesWhatIsNotAForwardRow(t *testing.T) {
	local := openTestRegistry(t)
	remote, _ := remoteTestRegistry(t)
	if remote.remote == nil {
		t.Fatal("remoteTestRegistry has no remote client")
	}
	calls := []struct {
		name string
		reg  *Registry
		put  func(Route) error
	}{
		{"local", local, local.PutForward},
		{"remote client", remote, remote.PutForward},
		{"raw remote request", remote, func(rt Route) error {
			_, err := remote.remote.call(context.Background(), remoteRequest{Method: "PutForward", TValue: rt}, nil)
			return err
		}},
	}
	for _, call := range calls {
		for _, c := range []struct {
			why  string
			edit func(*Route)
		}{
			{"an instance row", func(rt *Route) { rt.Kind = "instance" }},
			{"no host", func(rt *Route) { rt.Host = "" }},
			{"no placement", func(rt *Route) { rt.Region = "" }},
			{"a residency code", func(rt *Route) { rt.Region = "eu" }},
			{"an empty fleet name", func(rt *Route) { rt.Region = "fleet/" }},
			{"a fleet name ValidTunnelName refuses", func(rt *Route) { rt.Region = "fleet/Not A Fleet" }},
		} {
			rt := validForward("shop.example.com", "home")
			c.edit(&rt)
			if err := call.put(rt); !errors.Is(err, ErrNotForward) {
				t.Errorf("%s: PutForward(%s) = %v, want ErrNotForward", call.name, c.why, err)
			}
			all, err := call.reg.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 0 {
				t.Fatalf("%s: PutForward(%s) wrote %+v", call.name, c.why, all)
			}
		}
	}
	// The raw request is not refused for its shape alone: a valid forward
	// row sent the same way is written, so the refusals above are the
	// worker's judgment of each argument.
	if _, err := remote.remote.call(context.Background(), remoteRequest{Method: "PutForward", TValue: validForward("shop.example.com", "home")}, nil); err != nil {
		t.Fatalf("raw remote PutForward of a valid forward row: %v", err)
	}
	if got, err := remote.Get("shop.example.com"); err != nil || got == nil || !got.InertForward() {
		t.Fatalf("raw remote PutForward of a valid row wrote %+v (%v)", got, err)
	}
}

// TestInertForwardChecksEachForbiddenField: one forbidden field set, and
// only that one, makes a forward row not inert.
func TestInertForwardChecksEachForbiddenField(t *testing.T) {
	ok := validForward("shop.example.com", "home")
	ok.FleetBox, ok.DNSStatus, ok.DNSCheckedAt, ok.CertExpiresAt, ok.CreatedAt = "box-1", "pointing", 7, 9, 11
	if !ok.InertForward() {
		t.Fatalf("a valid forward row is not inert: %+v", ok)
	}
	n := 0
	for f, class := range forwardShape {
		if class != "forbidden" {
			continue
		}
		n++
		rt := ok
		setNonZero(t, &rt, f)
		if rt.InertForward() {
			t.Errorf("InertForward() true with %s set", f)
		}
	}
	if n != len(ForwardForbidden) || n == 0 {
		t.Fatalf("checked %d forbidden fields, ForwardForbidden has %d", n, len(ForwardForbidden))
	}
	hand := ok
	hand.Kind = "instance"
	if hand.IsForward() || hand.InertForward() {
		t.Error("an instance row reads as a forward row")
	}
}

// TestPutForwardWritesTheExactShape: declared columns come from the call,
// observational ones and CreatedAt are kept, FleetBox is kept while Region is
// unchanged and cleared when it changes, and every forbidden column is zero
// whatever the stored row or the call carried.
func TestPutForwardWritesTheExactShape(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	if err := reg.PutForward(validForward(host, "home")); err != nil {
		t.Fatal(err)
	}
	first, err := reg.Get(host)
	if err != nil || first == nil {
		t.Fatalf("Get = %v, %v", first, err)
	}
	if first.CreatedAt == 0 {
		t.Fatal("a minted forward row has no CreatedAt")
	}
	if _, err := reg.sql.Exec(`UPDATE routes SET tunnel = 't1', caps = 'x', unit = 'u.service', seed = 's',
dns_status = 'pointing', dns_checked_at = 7, cert_expires_at = 5, fleet_box = 'box-1', created_at = 1000 WHERE host = ?`, host); err != nil {
		t.Fatal(err)
	}
	stored, err := reg.Get(host)
	if err != nil || stored.Tunnel != "t1" || stored.Caps != "x" || stored.Unit != "u.service" || stored.Seed != "s" ||
		stored.DNSStatus != "pointing" || stored.DNSCheckedAt != 7 || stored.CertExpiresAt != 5 || stored.FleetBox != "box-1" || stored.CreatedAt != 1000 {
		t.Fatalf("raw SQL did not persist: %+v, %v", stored, err)
	}

	// The call carries every forbidden field, a binding, observations, a
	// status and a provisioned mark of its own: none of them is written.
	in := validForward(host, "home")
	in.Status, in.Provisioned = "failed", false
	in.Channel, in.RateLimit, in.Slug = "stable", `{"rps":9}`, "shop2"
	in.FleetBox, in.DNSStatus, in.DNSCheckedAt, in.CertExpiresAt, in.CreatedAt = "box-9", "elsewhere", 99, 99, 99
	for _, c := range ForwardForbidden {
		setNonZero(t, &in, c.Field)
	}
	if err := reg.PutForward(in); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get(host)
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	want := Route{
		Host: host, Kind: KindForward, Slug: "shop2", App: "shop", Account: "bah",
		Region: PlacementTarget("home"), Channel: "stable", RateLimit: `{"rps":9}`,
		Status: "ready", Provisioned: true, CreatedAt: 1000,
		FleetBox: "box-1", DNSStatus: "pointing", DNSCheckedAt: 7, CertExpiresAt: 5,
	}
	if *got != want {
		t.Fatalf("after PutForward:\n got %+v\nwant %+v", *got, want)
	}
	if !got.InertForward() {
		t.Fatalf("PutForward left a row that is not inert: %+v", *got)
	}

	moved := validForward(host, "away")
	if err := reg.PutForward(moved); err != nil {
		t.Fatal(err)
	}
	got, err = reg.Get(host)
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if got.FleetBox != "" {
		t.Fatalf("FleetBox = %q after Region moved home -> away, want empty", got.FleetBox)
	}
	if got.Region != PlacementTarget("away") || got.DNSStatus != "pointing" || got.DNSCheckedAt != 7 || got.CertExpiresAt != 5 || got.CreatedAt != 1000 {
		t.Fatalf("after the move: %+v", *got)
	}
}

// TestPutForwardWritesTheLabelAsFleetBox (managed fleets 1b, rule 3): a
// labelled forward row stores its label and carries it as FleetBox, whatever
// the call's FleetBox or the stored binding says; a relabel, a move to
// another fleet and a stray fleet_box are all put right by the next put. A
// put that drops the label goes back to today's rule: FleetBox kept while
// the region is unchanged.
func TestPutForwardWritesTheLabelAsFleetBox(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	read := func(why string) Route {
		t.Helper()
		got, err := reg.Get(host)
		if err != nil || got == nil {
			t.Fatalf("%s: Get = %v, %v", why, got, err)
		}
		if !got.InertForward() {
			t.Fatalf("%s: not inert: %+v", why, *got)
		}
		return *got
	}
	put := func(fleet, label, box string) {
		t.Helper()
		in := validForward(host, fleet)
		in.FleetLabel, in.FleetBox = label, box
		if err := reg.PutForward(in); err != nil {
			t.Fatal(err)
		}
	}

	put("pi", "pi-2", "pi-9") // the call's own FleetBox is never written
	if got := read("minted"); got.FleetLabel != "pi-2" || got.FleetBox != "pi-2" {
		t.Fatalf("minted labelled row: label %q box %q, want pi-2 pi-2", got.FleetLabel, got.FleetBox)
	}

	if _, err := reg.sql.Exec(`UPDATE routes SET fleet_box = 'pi-1' WHERE host = ?`, host); err != nil {
		t.Fatal(err)
	}
	put("pi", "pi-2", "")
	if got := read("stray box"); got.FleetLabel != "pi-2" || got.FleetBox != "pi-2" {
		t.Fatalf("after a stray fleet_box: label %q box %q, want pi-2 pi-2", got.FleetLabel, got.FleetBox)
	}

	put("pi", "pi-1", "")
	if got := read("relabelled"); got.FleetLabel != "pi-1" || got.FleetBox != "pi-1" {
		t.Fatalf("relabelled: label %q box %q, want pi-1 pi-1", got.FleetLabel, got.FleetBox)
	}

	put("away", "away-1", "")
	if got := read("moved"); got.Region != PlacementTarget("away") || got.FleetLabel != "away-1" || got.FleetBox != "away-1" {
		t.Fatalf("moved to another fleet: region %q label %q box %q", got.Region, got.FleetLabel, got.FleetBox)
	}

	put("away", "", "")
	if got := read("unlabelled"); got.FleetLabel != "" || got.FleetBox != "away-1" {
		t.Fatalf("label dropped, region unchanged: label %q box %q, want \"\" away-1 (kept, today's rule)", got.FleetLabel, got.FleetBox)
	}
	put("pi", "", "")
	if got := read("unlabelled move"); got.FleetLabel != "" || got.FleetBox != "" {
		t.Fatalf("unlabelled move: label %q box %q, want both empty", got.FleetLabel, got.FleetBox)
	}
}

// TestPutForwardSanitisesEachForbiddenColumn: each forbidden column, set on
// a stored forward row by raw SQL, reads back zero after PutForward. This
// also proves each entry's Column is its Field's column. Each column gets a
// row of its own, so one miss does not leak into the next.
func TestPutForwardSanitisesEachForbiddenColumn(t *testing.T) {
	reg := openTestRegistry(t)
	for _, c := range ForwardForbidden {
		host := strings.ReplaceAll(c.Column, "_", "-") + ".example.com"
		if err := reg.PutForward(validForward(host, "home")); err != nil {
			t.Fatalf("%s: %v", c.Field, err)
		}
		var v any = "x"
		if c.Type == "INTEGER" {
			v = 1
		}
		if _, err := reg.sql.Exec(`UPDATE routes SET `+c.Column+` = ? WHERE host = ?`, v, host); err != nil {
			t.Fatalf("%s: %v", c.Column, err)
		}
		before, err := reg.Get(host)
		if err != nil || before == nil {
			t.Fatalf("%s: Get = %v, %v", c.Column, before, err)
		}
		if reflect.ValueOf(*before).FieldByName(c.Field).IsZero() {
			t.Fatalf("column %s set by raw SQL, but field %s reads zero: the entry pairs the wrong column", c.Column, c.Field)
		}
		if before.InertForward() {
			t.Fatalf("%s set: the row still reads inert", c.Field)
		}
		if err := reg.PutForward(validForward(host, "home")); err != nil {
			t.Fatalf("%s: PutForward: %v", c.Field, err)
		}
		after, err := reg.Get(host)
		if err != nil || after == nil {
			t.Fatalf("%s: Get = %v, %v", c.Column, after, err)
		}
		if !reflect.ValueOf(*after).FieldByName(c.Field).IsZero() {
			t.Errorf("PutForward kept forbidden %s (%s) = %v", c.Field, c.Column, reflect.ValueOf(*after).FieldByName(c.Field))
		}
		if !after.InertForward() {
			t.Errorf("%s: row not inert after PutForward: %+v", c.Field, *after)
		}
	}
}

// TestPutForwardRefusesAHeldHost: a non-forward row at the host is another
// writer's; PutForward returns ErrHostHeld and changes nothing. A call that
// is not a forward row is refused and writes nothing.
func TestPutForwardRefusesAHeldHost(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	if err := reg.Upsert(Route{Host: host, Kind: "instance", Status: "ready", App: "shop", Account: "bah",
		Socket: "/run/carlos/instances/shop.example.com/app.sock", Region: PlacementTarget("home")}); err != nil {
		t.Fatal(err)
	}
	before, err := reg.Get(host)
	if err != nil || before == nil {
		t.Fatalf("Get = %v, %v", before, err)
	}
	err = reg.PutForward(validForward(host, "home"))
	if !errors.Is(err, ErrHostHeld) {
		t.Fatalf("PutForward over an instance row = %v, want ErrHostHeld", err)
	}
	after, err := reg.Get(host)
	if err != nil || after == nil || *after != *before {
		t.Fatalf("the instance row changed:\nbefore %+v\nafter  %+v (%v)", *before, after, err)
	}

	notForward := validForward("other.example.com", "home")
	notForward.Kind = "instance"
	if err := reg.PutForward(notForward); !errors.Is(err, ErrNotForward) {
		t.Fatalf("PutForward(instance row) = %v, want ErrNotForward", err)
	}
	if got, err := reg.Get("other.example.com"); err != nil || got != nil {
		t.Fatalf("a refused PutForward wrote a row: %+v, %v", got, err)
	}
}

// TestDeleteForwardLeavesOtherRows: DeleteForward deletes a forward row and
// nothing else.
func TestDeleteForwardLeavesOtherRows(t *testing.T) {
	reg := openTestRegistry(t)
	const hand, fwd = "hand.example.com", "shop.example.com"
	if err := reg.Upsert(Route{Host: hand, Kind: "instance", Status: "ready", Region: PlacementTarget("home")}); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutForward(validForward(fwd, "home")); err != nil {
		t.Fatal(err)
	}
	deleted, err := reg.DeleteForward(hand)
	if err != nil || deleted {
		t.Fatalf("DeleteForward(hand row) = %v, %v; want false, nil", deleted, err)
	}
	if got, err := reg.Get(hand); err != nil || got == nil {
		t.Fatalf("the hand row is gone: %v, %v", got, err)
	}
	deleted, err = reg.DeleteForward(fwd)
	if err != nil || !deleted {
		t.Fatalf("DeleteForward(forward row) = %v, %v; want true, nil", deleted, err)
	}
	if got, err := reg.Get(fwd); err != nil || got != nil {
		t.Fatalf("the forward row is still there: %v, %v", got, err)
	}
	if deleted, err := reg.DeleteForward("none.example.com"); err != nil || deleted {
		t.Fatalf("DeleteForward(unknown) = %v, %v; want false, nil", deleted, err)
	}
}

// TestForwardCallsOverRemote: both writers cross the remote transport, and
// ErrHostHeld survives it.
func TestForwardCallsOverRemote(t *testing.T) {
	reg, _ := remoteTestRegistry(t)
	const host, held = "shop.example.com", "held.example.com"
	if err := reg.PutForward(validForward(host, "home")); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get(host)
	if err != nil || got == nil || !got.InertForward() || got.Region != PlacementTarget("home") {
		t.Fatalf("remote PutForward: %+v, %v", got, err)
	}
	if err := reg.Upsert(Route{Host: held, Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutForward(validForward(held, "home")); !errors.Is(err, ErrHostHeld) {
		t.Fatalf("remote PutForward over an instance row = %v, want ErrHostHeld", err)
	}
	if deleted, err := reg.DeleteForward(held); err != nil || deleted {
		t.Fatalf("remote DeleteForward(instance row) = %v, %v", deleted, err)
	}
	if deleted, err := reg.DeleteForward(host); err != nil || !deleted {
		t.Fatalf("remote DeleteForward(forward row) = %v, %v", deleted, err)
	}
	if got, err := reg.Get(host); err != nil || got != nil {
		t.Fatalf("remote DeleteForward left %+v, %v", got, err)
	}
}

// TestForwardRowRefusesPagesOff: pages_off is forbidden on a forward row. A
// row carrying it is not inert, and PutForward over a corrupted row writes it
// back to zero.
func TestForwardRowRefusesPagesOff(t *testing.T) {
	rt := validForward("shop.example.com", "home")
	if !rt.InertForward() {
		t.Fatalf("a valid forward row is not inert: %+v", rt)
	}
	rt.PagesOff = true
	if rt.InertForward() {
		t.Error("InertForward() true with PagesOff set")
	}
	if forwardShape["PagesOff"] != "forbidden" {
		t.Errorf("forwardShape[PagesOff] = %q, want forbidden", forwardShape["PagesOff"])
	}

	reg := openTestRegistry(t)
	if err := reg.PutForward(validForward("shop.example.com", "home")); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.sql.Exec(`UPDATE routes SET pages_off = 1 WHERE host = ?`, "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	if got, err := reg.Get("shop.example.com"); err != nil || got == nil || got.InertForward() {
		t.Fatalf("a forward row with pages_off=1 reads as inert: %+v (%v)", got, err)
	}
	if err := reg.PutForward(validForward("shop.example.com", "home")); err != nil {
		t.Fatal(err)
	}
	if got, err := reg.Get("shop.example.com"); err != nil || got == nil || got.PagesOff || !got.InertForward() {
		t.Fatalf("PutForward left %+v (%v), want pages_off cleared", got, err)
	}
}
