package release

import (
	"context"
	"errors"
	"os/exec"
	"testing"
)

const signinKey = "apps/bab/shop/instances/a.example.com.json"
const signinScope = "apps/bab/shop"

// putHook wraps a Store so a test can intercept Put.
type putHook struct {
	Store
	put func(context.Context, string, []byte, string) (string, error)
}

func (h putHook) Put(ctx context.Context, k string, b []byte, m string) (string, error) {
	return h.put(ctx, k, b, m)
}

func signinGen(t *testing.T, s Store) uint64 {
	t.Helper()
	idx, _, err := ReadChangeIndex(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return idx.Entries[signinScope]
}

func TestSigninBumpChangeIndexPastFloors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	if err := BumpChangeIndex(ctx, s, signinKey); err != nil {
		t.Fatal(err)
	}
	// Floor above gen+1: the floor wins.
	got, err := BumpChangeIndexPast(ctx, s, signinKey, 500)
	if err != nil || got != 500 || signinGen(t, s) != 500 {
		t.Fatalf("got %d, %v; stored %d; want 500", got, err, signinGen(t, s))
	}
	// Floor at or below gen: gen+1 wins.
	got, err = BumpChangeIndexPast(ctx, s, signinKey, 10)
	if err != nil || got != 501 || signinGen(t, s) != 501 {
		t.Fatalf("got %d, %v; want 501", got, err)
	}
	got, err = BumpChangeIndexPast(ctx, s, signinKey, 501)
	if err != nil || got != 502 {
		t.Fatalf("got %d, %v; want 502", got, err)
	}
}

func TestSigninBumpChangeIndexPastRetriesLostCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := NewDirStore(t.TempDir())
	puts := 0
	s := putHook{Store: base, put: func(ctx context.Context, k string, b []byte, m string) (string, error) {
		puts++
		if puts <= 2 {
			return "", ErrCASConflict
		}
		return base.Put(ctx, k, b, m)
	}}
	got, err := BumpChangeIndexPast(ctx, s, signinKey, 7)
	if err != nil || got != 7 || puts != 3 || signinGen(t, base) != 7 {
		t.Fatalf("got %d, %v, puts %d", got, err, puts)
	}
}

func TestSigninBumpChangeIndexPastReturnsErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := NewDirStore(t.TempDir())

	// Lost CAS every time: gives up after the attempt limit.
	puts := 0
	s := putHook{Store: base, put: func(context.Context, string, []byte, string) (string, error) {
		puts++
		return "", ErrCASConflict
	}}
	got, err := BumpChangeIndexPast(ctx, s, signinKey, 7)
	if !errors.Is(err, ErrCASConflict) || got != 0 || puts != changeIndexAttempts {
		t.Fatalf("got %d, %v, puts %d", got, err, puts)
	}

	// Any other put error comes back at once.
	boom := errors.New("boom")
	puts = 0
	s.put = func(context.Context, string, []byte, string) (string, error) { puts++; return "", boom }
	if got, err = BumpChangeIndexPast(ctx, s, signinKey, 7); !errors.Is(err, boom) || got != 0 || puts != 1 {
		t.Fatalf("got %d, %v, puts %d", got, err, puts)
	}

	// A key with no change scope is refused.
	if _, err = BumpChangeIndexPast(ctx, base, "releases/x", 7); err == nil {
		t.Fatal("scopeless key accepted")
	}

	// An unknown schema is an error, never an empty index.
	if _, err := base.Put(ctx, ChangeIndexKey, []byte(`{"schema":2,"entries":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err = BumpChangeIndexPast(ctx, base, signinKey, 7); !errors.Is(err, ErrChangeIndexSchema) {
		t.Fatalf("err = %v", err)
	}

	// A cancelled context stops the retry wait.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	s2 := putHook{Store: NewDirStore(t.TempDir()), put: func(context.Context, string, []byte, string) (string, error) {
		return "", ErrCASConflict
	}}
	if _, err = BumpChangeIndexPast(cctx, s2, signinKey, 7); err == nil {
		t.Fatal("cancelled context not reported")
	}
}

func TestSigninBumpChangeIndexPastSurvivesPlusOneWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	const floor = uint64(1)<<60 + 12345 // above 2^53: a float64 would round it
	got, err := BumpChangeIndexPast(ctx, s, signinKey, floor)
	if err != nil || got != floor {
		t.Fatalf("got %d, %v", got, err)
	}
	if err := BumpChangeIndex(ctx, s, signinKey); err != nil {
		t.Fatal(err)
	}
	if g := signinGen(t, s); g != floor+1 {
		t.Fatalf("after +1 writer: %d, want %d", g, floor+1)
	}
	got, err = BumpChangeIndexPast(ctx, s, signinKey, floor)
	if err != nil || got != floor+2 {
		t.Fatalf("got %d, %v; want %d", got, err, floor+2)
	}
}

func TestSigninBumpChangeIndexPastCreatesAbsentIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	if _, _, err := s.Get(ctx, ChangeIndexKey); !errors.Is(err, errors.ErrUnsupported) && err == nil {
		t.Fatal("index should start absent")
	}
	got, err := BumpChangeIndexPast(ctx, s, signinKey, 42)
	if err != nil || got != 42 || signinGen(t, s) != 42 {
		t.Fatalf("got %d, %v", got, err)
	}
	// Floor 0 on an absent index still moves the scope to 1.
	s2 := NewDirStore(t.TempDir())
	if got, err = BumpChangeIndexPast(ctx, s2, signinKey, 0); err != nil || got != 1 {
		t.Fatalf("got %d, %v; want 1", got, err)
	}
}

// SigninGateFloor is the first release that carries the sign-in gate. v0.62.0
// was published without it, so the gate ships in v0.63.0.
func TestSigninGateFloorPinned(t *testing.T) {
	t.Parallel()
	if SigninGateFloor != "v0.63.0" {
		t.Fatalf("SigninGateFloor = %q, want v0.63.0", SigninGateFloor)
	}
	v, ok := ParseReleaseVersion(SigninGateFloor)
	if !ok {
		t.Fatalf("%q does not parse", SigninGateFloor)
	}
	if min, _ := ParseReleaseVersion("v0.52.0"); v.Compare(min) < 0 {
		t.Fatalf("%s is below the v0.52.0 minimum", SigninGateFloor)
	}
}

// TestSigninGateFloorTagCarriesTheFloor: once the floor's tag exists, its
// own tree must declare the constant. The branch was named for v0.57.0 and
// five releases were then cut without it, each a box that would pass the
// floor and ignore a sign-in gate; this fails instead. A checkout with no
// git or no such tag has nothing to check.
func TestSigninGateFloorTagCarriesTheFloor(t *testing.T) {
	const decl = "const SigninGateFloor ="
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	// The check sees the fault it is for: v0.61.1 has no sign-in gate.
	if answer, detail := floorTagDeclares(".", "v0.61.1", decl); answer == floorTagCarries {
		t.Fatalf("v0.61.1 is said to carry the sign-in gate: %s", detail)
	}
	switch answer, detail := floorTagDeclares(".", SigninGateFloor, decl); answer {
	case floorTagUnknown:
		t.Logf("cannot check tag %s here: %s", SigninGateFloor, detail)
	case floorTagLacks:
		t.Fatalf("tag %s does not carry SigninGateFloor (%s): that release was cut without the sign-in gate; re-pin the floor to the release that carries it", SigninGateFloor, detail)
	}
}
