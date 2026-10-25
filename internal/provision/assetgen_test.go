package provision

import (
	"context"
	"errors"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

var assetGenShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

func assetGenTestRecord(t *testing.T, s release.Store, host string) Record {
	t.Helper()
	rec := Record{
		Schema: 1, Host: host, Slug: "shop", App: "shop", Account: "abc",
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev",
	}
	if err := CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestSetRecordAssetGen: the purge's writer replaces the record's generation
// through the one CAS scaffold; the same
// generation again writes nothing; a gone record is os.ErrNotExist; a value
// that is not a generation is refused before any read.
func TestSetRecordAssetGen(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := assetGenTestRecord(t, s, "shop.example.com")
	key := RecordKey(rec.Account, rec.App, rec.Host)
	etag := func() string {
		t.Helper()
		_, tag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return tag
	}
	before := etag()
	gen, err := NewAssetGen()
	if err != nil {
		t.Fatal(err)
	}
	if err := SetRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host, gen); err != nil {
		t.Fatalf("SetRecordAssetGen: %v", err)
	}
	got, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	if got.AssetGen != gen {
		t.Fatalf("AssetGen = %q, want %q", got.AssetGen, gen)
	}
	written := etag()
	if written == before {
		t.Fatal("the record's etag did not move: nothing was written")
	}
	if got.Region != rec.Region || got.Channel != rec.Channel || !got.CreatedAt.Equal(rec.CreatedAt) {
		t.Fatalf("the write moved other fields: %+v", got)
	}

	// The same generation again: the record already says it.
	if err := SetRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host, gen); err != nil {
		t.Fatalf("SetRecordAssetGen, same value: %v", err)
	}
	if etag() != written {
		t.Fatal("an unchanged generation wrote")
	}

	if err := SetRecordAssetGen(ctx, s, rec.Account, rec.App, "gone.example.com", gen); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SetRecordAssetGen on a missing record = %v, want os.ErrNotExist", err)
	}
	for _, bad := range []string{"", "ABCDEF0123456789", "0123", "0123456789abcdefg"} {
		if err := SetRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host, bad); err == nil {
			t.Errorf("SetRecordAssetGen(%q) = nil, want a refusal", bad)
		}
	}
	if final, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host); err != nil || final.AssetGen != gen {
		t.Fatalf("a refused value wrote: %+v, %v", final, err)
	}
}

// TestEnsureAssetGen: a record without a generation is given one; a record
// that carries one keeps it.
func TestEnsureAssetGen(t *testing.T) {
	var rec Record
	if err := EnsureAssetGen(&rec); err != nil || !assetGenShape.MatchString(rec.AssetGen) {
		t.Fatalf("EnsureAssetGen on an empty record: %q, %v", rec.AssetGen, err)
	}
	kept := Record{AssetGen: "0123456789abcdef"}
	if err := EnsureAssetGen(&kept); err != nil || kept.AssetGen != "0123456789abcdef" {
		t.Fatalf("EnsureAssetGen replaced a generation: %q, %v", kept.AssetGen, err)
	}
}

// TestCreateRecordReplicaMintsAssetGen: a replica record is an instance
// record like any other, so it draws its own generation at create.
func TestCreateRecordReplicaMintsAssetGen(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	home := assetGenTestRecord(t, s, "shop.example.com")
	rep, err := Replica(home, "shop-uk.example.com", "uk")
	if err != nil {
		t.Fatal(err)
	}
	if err := CreateRecordReplica(ctx, s, rep); err != nil {
		t.Fatal(err)
	}
	got, err := GetRecord(ctx, s, home.Account, home.App, "shop-uk.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !assetGenShape.MatchString(got.AssetGen) {
		t.Fatalf("replica AssetGen = %q, want 16 lowercase hex", got.AssetGen)
	}
}

// TestMintRecordAssetGen: a record without a generation gets one; a record
// with one keeps it and nothing is written; a gone record is
// os.ErrNotExist.
func TestMintRecordAssetGen(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := assetGenTestRecord(t, s, "shop.example.com")
	gen, minted, err := MintRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil || !minted || !assetGenShape.MatchString(gen) {
		t.Fatalf("mint on an empty record = %q, %v, %v", gen, minted, err)
	}
	if got, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host); err != nil || got.AssetGen != gen {
		t.Fatalf("stored %+v, %v; want %q", got, err, gen)
	}
	_, tag, err := s.Get(ctx, RecordKey(rec.Account, rec.App, rec.Host))
	if err != nil {
		t.Fatal(err)
	}
	again, minted, err := MintRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil || minted || again != gen {
		t.Fatalf("mint on a minted record = %q, %v, %v; want %q kept", again, minted, err, gen)
	}
	if _, after, _ := s.Get(ctx, RecordKey(rec.Account, rec.App, rec.Host)); after != tag {
		t.Fatal("a mint over an existing generation wrote")
	}
	if _, _, err := MintRecordAssetGen(ctx, s, rec.Account, rec.App, "gone.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mint on a missing record = %v, want os.ErrNotExist", err)
	}
}

// interleavingStore lands another writer's generation (a purge) on key
// between the mint's read and its first write, so that write loses its CAS
// race. Not acceptance: a stand-in for a concurrent writer.
type interleavingStore struct {
	release.Store
	key, acct, app, host, theirs string
	done                         bool
}

func (s *interleavingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key && !s.done {
		s.done = true
		// Its own context: the competing writer is another request, not a
		// write nested in this one's WriteRecord.
		if err := SetRecordAssetGen(context.Background(), s.Store, s.acct, s.app, s.host, s.theirs); err != nil {
			return "", err
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// TestMintRecordAssetGenKeepsAConcurrentGeneration: the mint read an empty
// record, then a purge landed its token before the mint's write. The write
// loses the CAS race, the retry re-reads, sees the purge's token and keeps
// it: the backfill never replaces a generation another operation reported.
func TestMintRecordAssetGenKeepsAConcurrentGeneration(t *testing.T) {
	ctx := context.Background()
	inner := release.NewDirStore(t.TempDir())
	rec := assetGenTestRecord(t, inner, "shop.example.com")
	const theirs = "0123456789abcdef"
	s := &interleavingStore{Store: inner, key: RecordKey(rec.Account, rec.App, rec.Host),
		acct: rec.Account, app: rec.App, host: rec.Host, theirs: theirs}
	gen, minted, err := MintRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host)
	if !s.done {
		t.Fatal("the interleaving never ran")
	}
	if err != nil || minted || gen != theirs {
		t.Fatalf("mint after a concurrent purge = %q, %v, %v; want the purge's %q, not minted", gen, minted, err, theirs)
	}
	if got, err := GetRecord(ctx, inner, rec.Account, rec.App, rec.Host); err != nil || got.AssetGen != theirs {
		t.Fatalf("stored %+v, %v; want the purge's %q kept", got, err, theirs)
	}
}
