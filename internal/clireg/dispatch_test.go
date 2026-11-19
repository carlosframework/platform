package clireg

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// record is what the fixture tree saw for one Dispatch call.
type record struct {
	leaf     string   // leaf ID reached, "" if a fallback ran
	raw      []string // the leaf's inv.Raw
	path     []string // the leaf's inv.Path
	fallback string   // ID of the branch whose Fallback ran
	args     []string // the fallback's args
	consumed []string // the fallback's consumed
}

// fixture builds the walk test tree. hostOn drives ops host's When.
func fixture(rec *record, hostOn *bool) *Node {
	leaf := func(name string, aliases ...string) *Node {
		return &Node{
			Name:     name,
			Aliases:  aliases,
			Audience: Customer,
			Run: func(inv *Invocation) error {
				rec.leaf = strings.Join(inv.Path, " ")
				rec.raw = inv.Raw
				rec.path = inv.Path
				return nil
			},
		}
	}
	fallback := func(id string) func(args, consumed []string) {
		return func(args, consumed []string) {
			rec.fallback = id
			rec.args = args
			rec.consumed = consumed
		}
	}
	all := OnAbsent | OnFlag | OnWord
	return &Node{
		Name:     "carlos",
		Fallback: fallback("<root>"),
		Children: []*Node{
			{
				Name:     "apps",
				Children: []*Node{leaf("set"), leaf("list", "ls")},
				Fallback: fallback("apps"),
			},
			{
				Name:        "instances",
				Children:    []*Node{leaf("create")},
				DefaultLeaf: leaf(""),
				DefaultOn:   all,
			},
			{
				Name:      "canary",
				Children:  []*Node{leaf("deploy"), leaf("ls", "list")},
				Default:   "deploy",
				DefaultOn: all,
			},
			{
				Name:     "config",
				Fallback: fallback("config"),
				Children: []*Node{{
					Name:      "destinations",
					Children:  []*Node{leaf("add"), leaf("list")},
					Default:   "list",
					DefaultOn: OnAbsent | OnFlag,
					Fallback:  fallback("config destinations"),
				}},
			},
			{
				Name: "system",
				Children: []*Node{
					{Name: "router", Transparent: true},
					leaf("update"),
				},
				Fallback: fallback("system"),
			},
			{
				Name: "ops",
				Children: []*Node{
					func() *Node {
						n := leaf("host")
						n.When = func() bool { return *hostOn }
						return n
					}(),
					leaf("litestream"),
				},
				Fallback: fallback("ops"),
			},
		},
	}
}

func TestDispatchWalk(t *testing.T) {
	tests := []struct {
		args   []string
		hostOn bool
		want   record
		ran    string // ID(Dispatch(...))
	}{
		{args: []string{"apps", "set", "x", "--y"},
			want: record{leaf: "apps set", raw: []string{"x", "--y"}, path: []string{"apps", "set"}}, ran: "apps set"},
		{args: []string{"apps", "ls", "-a", "b"},
			want: record{leaf: "apps list", raw: []string{"-a", "b"}, path: []string{"apps", "list"}}, ran: "apps list"},
		{args: []string{"instances"},
			want: record{leaf: "instances", raw: []string{}, path: []string{"instances"}}, ran: "instances"},
		{args: []string{"instances", "--x"},
			want: record{leaf: "instances", raw: []string{"--x"}, path: []string{"instances"}}, ran: "instances"},
		{args: []string{"instances", "foo", "bar"},
			want: record{leaf: "instances", raw: []string{"foo", "bar"}, path: []string{"instances"}}, ran: "instances"},
		{args: []string{"instances", "create", "a"},
			want: record{leaf: "instances create", raw: []string{"a"}, path: []string{"instances", "create"}}, ran: "instances create"},
		{args: []string{"canary", "./site"},
			want: record{leaf: "canary deploy", raw: []string{"./site"}, path: []string{"canary", "deploy"}}, ran: "canary deploy"},
		{args: []string{"canary"},
			want: record{leaf: "canary deploy", raw: []string{}, path: []string{"canary", "deploy"}}, ran: "canary deploy"},
		{args: []string{"canary", "list"},
			want: record{leaf: "canary ls", raw: []string{}, path: []string{"canary", "ls"}}, ran: "canary ls"},
		{args: []string{"config", "destinations", "zzz"},
			want: record{fallback: "config destinations", args: []string{"zzz"}, consumed: []string{"config", "destinations"}}, ran: "config destinations"},
		{args: []string{"config", "destinations", "--global"},
			want: record{leaf: "config destinations list", raw: []string{"--global"}, path: []string{"config", "destinations", "list"}}, ran: "config destinations list"},
		{args: []string{"config", "destinations"},
			want: record{leaf: "config destinations list", raw: []string{}, path: []string{"config", "destinations", "list"}}, ran: "config destinations list"},
		{args: []string{"system", "router", "update", "-y"},
			want: record{leaf: "system update", raw: []string{"-y"}, path: []string{"system", "update"}}, ran: "system update"},
		{args: []string{"system", "router"},
			want: record{fallback: "system", args: []string{}, consumed: []string{"system", "router"}}, ran: "system"},
		{args: []string{"system", "router", "router"},
			want: record{fallback: "system", args: []string{"router"}, consumed: []string{"system", "router"}}, ran: "system"},
		{args: []string{"system", "router", "nope"},
			want: record{fallback: "system", args: []string{"nope"}, consumed: []string{"system", "router"}}, ran: "system"},
		{args: []string{"system"},
			want: record{fallback: "system", args: []string{}, consumed: []string{"system"}}, ran: "system"},
		{args: []string{"ops", "host", "resolve"}, hostOn: false,
			want: record{fallback: "ops", args: []string{"host", "resolve"}, consumed: []string{"ops"}}, ran: "ops"},
		{args: []string{"ops", "host", "resolve"}, hostOn: true,
			want: record{leaf: "ops host", raw: []string{"resolve"}, path: []string{"ops", "host"}}, ran: "ops host"},
		{args: []string{"apps", "zz"},
			want: record{fallback: "apps", args: []string{"zz"}, consumed: []string{"apps"}}, ran: "apps"},
		{args: []string{"nope"},
			want: record{fallback: "<root>", args: []string{"nope"}, consumed: []string{}}, ran: ""},
	}
	for _, tc := range tests {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			var got record
			hostOn := tc.hostOn
			root := fixture(&got, &hostOn)
			ran := Dispatch(root, tc.args)
			if !equalRecord(got, tc.want) {
				t.Errorf("Dispatch(%q):\n got %+v\nwant %+v", tc.args, got, tc.want)
			}
			if ran[0] != root {
				t.Errorf("Dispatch(%q) path does not start at the root", tc.args)
			}
			if id := ID(ran); id != tc.ran {
				t.Errorf("ID(Dispatch(%q)) = %q, want %q", tc.args, id, tc.ran)
			}
		})
	}
}

// equalRecord compares records treating nil and empty slices alike.
func equalRecord(a, b record) bool {
	norm := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	return a.leaf == b.leaf && a.fallback == b.fallback &&
		reflect.DeepEqual(norm(a.raw), norm(b.raw)) &&
		reflect.DeepEqual(norm(a.path), norm(b.path)) &&
		reflect.DeepEqual(norm(a.args), norm(b.args)) &&
		reflect.DeepEqual(norm(a.consumed), norm(b.consumed))
}

func TestDispatchRawIsUnchanged(t *testing.T) {
	var got record
	off := false
	args := []string{"apps", "set", "x", "--y"}
	Dispatch(fixture(&got, &off), args)
	if !reflect.DeepEqual(args, []string{"apps", "set", "x", "--y"}) {
		t.Fatalf("Dispatch changed its args: %q", args)
	}
}

type errCall struct {
	who  string
	path []string
	err  error
}

func TestDispatchOnError(t *testing.T) {
	boom := errors.New("e")
	var calls []errCall
	onError := func(who string) func([]string, error) {
		return func(path []string, err error) {
			calls = append(calls, errCall{who, path, err})
		}
	}
	failing := func(name string) *Node {
		return &Node{Name: name, Audience: Customer, Run: func(*Invocation) error { return boom }}
	}
	ok := &Node{Name: "ok", Audience: Customer, Run: func(*Invocation) error { return nil }}
	root := &Node{
		Name: "carlos",
		Children: []*Node{
			{
				Name:     "auth",
				OnError:  onError("auth"),
				Children: []*Node{failing("login"), ok},
				Fallback: func(_, _ []string) {},
			},
			{
				Name:    "billing",
				OnError: onError("billing"),
				Children: []*Node{{
					Name:     "plans",
					OnError:  onError("billing plans"),
					Children: []*Node{failing("set")},
					Fallback: func(_, _ []string) {},
				}, {
					Name:     "other",
					Children: []*Node{failing("get")},
					Fallback: func(_, _ []string) {},
				}},
				Fallback: func(_, _ []string) {},
			},
		},
		Fallback: func(_, _ []string) {},
	}

	check := func(args []string, want []errCall) {
		t.Helper()
		calls = nil
		Dispatch(root, args)
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("Dispatch(%q) OnError calls = %+v, want %+v", args, calls, want)
		}
	}
	check([]string{"auth", "login", "-x"}, []errCall{{"auth", []string{"auth", "login"}, boom}})
	check([]string{"auth", "ok"}, nil)
	check([]string{"billing", "plans", "set"}, []errCall{{"billing plans", []string{"billing", "plans", "set"}, boom}})
	check([]string{"billing", "other", "get"}, []errCall{{"billing", []string{"billing", "other", "get"}, boom}})
}

func TestDispatchErrorWithoutOnErrorPanics(t *testing.T) {
	root := &Node{
		Name:     "carlos",
		Fallback: func(_, _ []string) {},
		Children: []*Node{{
			Name:     "auth",
			Fallback: func(_, _ []string) {},
			Children: []*Node{{Name: "login", Audience: Customer, Run: func(*Invocation) error { return errors.New("e") }}},
		}},
	}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("Dispatch did not panic")
		}
		if msg, _ := r.(string); !strings.Contains(msg, "auth login") {
			t.Fatalf("panic %v does not name the ID", r)
		}
	}()
	Dispatch(root, []string{"auth", "login"})
}

// TestDispatchErrReturnsUnhandled: DispatchErr returns, with the path, the
// error a leaf or a FallbackErr returned when no OnError on the path takes
// it, and nil when one does or nothing failed.
func TestDispatchErrReturnsUnhandled(t *testing.T) {
	boom := errors.New("e")
	var handledBy []string
	root := &Node{
		Name:     "carlos",
		Fallback: func(_, _ []string) {},
		Children: []*Node{{
			Name:        "media",
			FallbackErr: func(args, _ []string) error { return fmt.Errorf("usage %q: %w", args, boom) },
			Children: []*Node{
				{Name: "convert", Audience: Customer, Run: func(*Invocation) error { return boom }},
				{Name: "status", Audience: Customer, Run: func(*Invocation) error { return nil }},
			},
		}, {
			Name:        "auth",
			OnError:     func(path []string, err error) { handledBy = append(handledBy, strings.Join(path, " ")) },
			FallbackErr: func(_, _ []string) error { return boom },
			Children:    []*Node{{Name: "login", Audience: Customer, Run: func(*Invocation) error { return boom }}},
		}},
	}
	if errs := Validate(root); len(errs) != 0 {
		t.Fatalf("a branch with only FallbackErr does not validate: %v", errs)
	}
	for _, tc := range []struct {
		args []string
		want error
		last string
	}{
		{[]string{"media", "convert"}, boom, "convert"},
		{[]string{"media", "status"}, nil, "status"},
		{[]string{"media", "nope"}, boom, "media"},
		{[]string{"auth", "login"}, nil, "login"},
		{[]string{"auth"}, nil, "auth"},
	} {
		path, err := DispatchErr(root, tc.args)
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("DispatchErr(%q) = %v, want %v", tc.args, err, tc.want)
		}
		if got := path[len(path)-1].Name; got != tc.last {
			t.Errorf("DispatchErr(%q) path ends at %q, want %q", tc.args, got, tc.last)
		}
	}
	if want := []string{"auth login", "auth"}; !reflect.DeepEqual(handledBy, want) {
		t.Errorf("auth's OnError saw %q, want %q", handledBy, want)
	}
	// Dispatch keeps its contract: an unhandled FallbackErr error panics.
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("Dispatch did not panic on an unhandled FallbackErr error")
		}
	}()
	Dispatch(root, []string{"media"})
}

func TestRawArgs(t *testing.T) {
	var seen []string
	run := RawArgs(func(args []string) { seen = args })
	if err := run(&Invocation{Path: []string{"a"}, Raw: []string{"x", "-y"}}); err != nil {
		t.Fatalf("RawArgs run returned %v", err)
	}
	if !reflect.DeepEqual(seen, []string{"x", "-y"}) {
		t.Fatalf("RawArgs passed %q", seen)
	}
	boom := errors.New("boom")
	runErr := RawArgsErr(func(args []string) error { seen = args; return boom })
	if err := runErr(&Invocation{Raw: []string{"z"}}); err != boom {
		t.Fatalf("RawArgsErr returned %v, want %v", err, boom)
	}
	if !reflect.DeepEqual(seen, []string{"z"}) {
		t.Fatalf("RawArgsErr passed %q", seen)
	}
}

func TestRunnable(t *testing.T) {
	var rec record
	off := false
	var got []string
	for _, e := range Runnable(fixture(&rec, &off)) {
		s := e.ID
		if e.Default {
			s += " (default)"
		}
		got = append(got, s)
	}
	want := []string{
		"apps set", "apps list",
		"instances (default)", "instances create",
		"canary deploy", "canary ls",
		"config destinations add", "config destinations list",
		"system update",
		"ops host", "ops litestream",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Runnable IDs:\n got %q\nwant %q", got, want)
	}
}

// TestDispatchConsumedKeepsTypedSpelling: a fallback sees the words as the
// person typed them, aliases included, not their canonical names.
func TestDispatchConsumedKeepsTypedSpelling(t *testing.T) {
	var got []string
	root := &Node{Name: "carlos", Fallback: func(_, _ []string) {}, Children: []*Node{{
		Name:    "system",
		Aliases: []string{"sys"},
		Children: []*Node{
			{Name: "router", Aliases: []string{"rt"}, Transparent: true},
			{Name: "update", Run: func(*Invocation) error { return nil }, Audience: Operator},
		},
		Fallback: func(_, consumed []string) { got = append([]string(nil), consumed...) },
	}}}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"sys", "zz"}, []string{"sys"}},
		{[]string{"sys", "rt"}, []string{"sys", "rt"}},
		{[]string{"system", "router", "zz"}, []string{"system", "router"}},
	} {
		got = nil
		Dispatch(root, c.args)
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%v: consumed %q, want %q", c.args, got, c.want)
		}
	}
}
