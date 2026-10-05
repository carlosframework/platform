package leasetest

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// failingReader yields some bytes and then an error, like a dropped upload.
type failingReader struct{ r io.Reader }

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errors.New("connection reset")
	}
	return n, err
}

func TestS3ServerFailedUploadStoresNothing(t *testing.T) {
	m := NewVersionedBucket()
	m.AddBucket("data")
	h, _ := NewS3Server(m)
	before := m.Snapshot()
	req := httptest.NewRequest(http.MethodPut, "/data/k", &failingReader{strings.NewReader("partial")})
	req.Header.Set("If-None-Match", "*")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("failed upload answered %d", rec.Code)
	}
	if m.Snapshot() != before {
		t.Fatalf("failed upload changed the bucket:\n%s", m.Snapshot())
	}
}
