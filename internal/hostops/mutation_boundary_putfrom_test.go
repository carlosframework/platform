package hostops

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// putFromRecorder is a raw store that records which keys reached its PutFrom
// and never reads the body, so a test can claim a large size with no bytes.
type putFromRecorder struct {
	release.Store
	streamed []string
}

func (p *putFromRecorder) PutFrom(_ context.Context, key string, _ io.ReadSeeker, _ int64, _ string) (string, error) {
	p.streamed = append(p.streamed, key)
	return "streamed", nil
}

var rootfsTestKey = release.ArtifactKey("bab", "shop", "0.1.0-1", release.RootfsArtifactFile)

// guardedRecorder is the claim boundary over a recording raw store, with
// the real classifier as its checker. decided lists every key the checker
// was asked about.
func guardedRecorder(t *testing.T) (release.PutStreamer, *putFromRecorder, *[]string) {
	t.Helper()
	raw := &putFromRecorder{Store: release.NewDirStore(t.TempDir())}
	var decided []string
	b, err := NewMutationBoundary(true, raw, func(ctx context.Context, tg MutationTarget) error {
		decided = append(decided, tg.Key)
		_, err := ClassifyMutation(ctx, raw, nil, tg)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ps, ok := b.(release.PutStreamer)
	if !ok {
		t.Fatalf("%T is not a PutStreamer", b)
	}
	return ps, raw, &decided
}

func TestMutationBoundaryStreamsACreateOnlyRootfsArtifact(t *testing.T) {
	ps, raw, decided := guardedRecorder(t)
	if _, err := ps.PutFrom(t.Context(), rootfsTestKey, strings.NewReader(""), release.PutFromFallbackMax+1, ""); err != nil {
		t.Fatalf("PutFrom: %v", err)
	}
	if len(*decided) != 1 || (*decided)[0] != rootfsTestKey {
		t.Fatalf("decided %v, want exactly the rootfs key", *decided)
	}
	if len(raw.streamed) != 1 || raw.streamed[0] != rootfsTestKey {
		t.Fatalf("raw PutFrom saw %v", raw.streamed)
	}
	if _, err := ps.PutFrom(t.Context(), rootfsTestKey, strings.NewReader(""), release.MaxRootfsBytes, ""); err != nil {
		t.Fatalf("PutFrom at the size limit: %v", err)
	}
}

// Preflight 3.3: the rootfs stream keeps a size bound, as the GeoIP one does.
func TestMutationBoundaryBoundsTheRootfsStream(t *testing.T) {
	for _, size := range []int64{0, release.MaxRootfsBytes + 1} {
		ps, raw, decided := guardedRecorder(t)
		_, err := ps.PutFrom(t.Context(), rootfsTestKey, strings.NewReader(""), size, "")
		if !errors.Is(err, ErrUnclassified) {
			t.Errorf("size %d: err = %v, want ErrUnclassified", size, err)
		}
		if len(*decided) != 0 || len(raw.streamed) != 0 {
			t.Errorf("size %d: decided %v, streamed %v; want neither", size, *decided, raw.streamed)
		}
	}
}

func TestMutationBoundaryStillBuffersEveryOtherLargePut(t *testing.T) {
	for _, c := range []struct{ name, key, ifMatch string }{
		{"a binary artifact", release.ArtifactKey("bab", "shop", "0.1.0-1", "linux-arm64"), ""},
		{"a conditional rootfs put", rootfsTestKey, "etag"},
	} {
		ps, raw, _ := guardedRecorder(t)
		_, err := ps.PutFrom(t.Context(), c.key, strings.NewReader(""), release.PutFromFallbackMax+1, c.ifMatch)
		if !errors.Is(err, release.ErrTooLargeForPut) || len(raw.streamed) != 0 {
			t.Errorf("%s: err = %v, streamed %v; want ErrTooLargeForPut and nothing streamed", c.name, err, raw.streamed)
		}
	}
}

func recordStoreOver(t *testing.T) (release.PutStreamer, *putFromRecorder) {
	t.Helper()
	raw := &putFromRecorder{Store: release.NewDirStore(t.TempDir())}
	records, err := NewConditionalRecordStore(raw, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	ps, ok := records.(release.PutStreamer)
	if !ok {
		t.Fatalf("%T is not a PutStreamer", records)
	}
	return ps, raw
}

func TestRecordStoreStreamsACreateOnlyRootfsArtifact(t *testing.T) {
	ps, raw := recordStoreOver(t)
	if _, err := ps.PutFrom(t.Context(), rootfsTestKey, strings.NewReader(""), release.PutFromFallbackMax+1, ""); err != nil {
		t.Fatalf("PutFrom: %v", err)
	}
	if len(raw.streamed) != 1 || raw.streamed[0] != rootfsTestKey {
		t.Fatalf("raw PutFrom saw %v", raw.streamed)
	}
}

func TestRecordStoreStillBuffersEveryOtherLargePut(t *testing.T) {
	for _, c := range []struct{ name, key, ifMatch string }{
		{"a binary artifact", release.ArtifactKey("bab", "shop", "0.1.0-1", "linux-arm64"), ""},
		{"a conditional rootfs put", rootfsTestKey, "etag"},
	} {
		ps, raw := recordStoreOver(t)
		_, err := ps.PutFrom(t.Context(), c.key, strings.NewReader(""), release.PutFromFallbackMax+1, c.ifMatch)
		if !errors.Is(err, release.ErrTooLargeForPut) || len(raw.streamed) != 0 {
			t.Errorf("%s: err = %v, streamed %v; want ErrTooLargeForPut and nothing streamed", c.name, err, raw.streamed)
		}
	}
}
