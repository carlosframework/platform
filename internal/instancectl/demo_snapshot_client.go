package instancectl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
)

type demoSnapshotRequest struct {
	Demo        demo.Descriptor `json:"demo"`
	OperationID string          `json:"operationId"`
	TransferID  string          `json:"transferId"`
	DBBytes     int64           `json:"dbBytes"`
	WALBytes    int64           `json:"walBytes"`
}
type demoSnapshotClose struct {
	OperationID string `json:"operationId"`
	TransferID  string `json:"transferId"`
}

// SnapshotDemo sends only bytes, counts and identity. The caller retains the
// source descriptors until this call returns. Close waits for root cleanup,
// even when the request context has been cancelled or the body is unread.
func (c *Client) SnapshotDemo(ctx context.Context, d demo.Descriptor, operationID string, db io.Reader, dbBytes int64, wal io.Reader, walBytes int64) (io.ReadCloser, error) {
	if !demobuild.ValidJobID(operationID) || db == nil || dbBytes <= 0 || dbBytes > democlaim.MaxSnapshotBytes || walBytes < 0 || walBytes > democlaim.MaxSnapshotBytes-dbBytes || wal == nil && walBytes != 0 {
		return nil, democlaim.ErrSnapshot
	}
	transfer, err := demobuild.NewJobID()
	if err != nil {
		return nil, err
	}
	in := demoSnapshotRequest{d, operationID, transfer, dbBytes, walBytes}
	body, kind, err := snapshotMultipart(in, db, wal)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, democlaim.SnapshotWindow)
	req, err := http.NewRequestWithContext(ctx, "POST", "http://control/demo-snapshot", body)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Content-Type", kind)
	client := c.httpClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, errors.Join(err, c.closeDemoSnapshot(in))
	}
	fail := func() (io.ReadCloser, error) {
		res.Body.Close()
		cancel()
		return nil, errors.Join(democlaim.ErrSnapshot, c.closeDemoSnapshot(in))
	}
	if res.StatusCode != http.StatusOK || c.Build != "" && res.Header.Get(BuildHeader) != c.Build {
		return fail()
	}
	n, err := strconv.ParseInt(res.Header.Get(democlaim.SnapshotBytesHeader), 10, 64)
	digest := res.Header.Get(democlaim.SnapshotSHA256Header)
	decoded, e := hex.DecodeString(digest)
	if err != nil || n <= 0 || n > democlaim.MaxSnapshotBytes || e != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != digest {
		return fail()
	}
	return &demoSnapshotBody{body: res.Body, c: c, in: in, cancel: cancel, ctx: ctx, meta: democlaim.Snapshot{SHA256: digest, Bytes: n}, hash: sha256.New()}, nil
}

func snapshotMultipart(in demoSnapshotRequest, db, wal io.Reader) (io.Reader, string, error) {
	// Multipart headers are tiny. Source descriptors stream directly without
	// an extra producer goroutine. Read one extra byte to expose lies.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	p, err := mw.CreateFormField("metadata")
	if err != nil {
		return nil, "", err
	}
	if err = json.NewEncoder(p).Encode(in); err != nil {
		return nil, "", err
	}
	if _, err = mw.CreateFormField("db"); err != nil {
		return nil, "", err
	}
	prefix := append([]byte(nil), buf.Bytes()...)
	buf.Reset()
	if _, err = mw.CreateFormField("wal"); err != nil {
		return nil, "", err
	}
	middle := append([]byte(nil), buf.Bytes()...)
	buf.Reset()
	if err = mw.Close(); err != nil {
		return nil, "", err
	}
	if wal == nil {
		wal = bytes.NewReader(nil)
	}
	return io.MultiReader(bytes.NewReader(prefix), io.LimitReader(db, in.DBBytes+1), bytes.NewReader(middle), io.LimitReader(wal, in.WALBytes+1), bytes.NewReader(buf.Bytes())), mw.FormDataContentType(), nil
}

func (c *Client) closeDemoSnapshot(in demoSnapshotRequest) error {
	// Independent of the upload deadline: root gets time to stop/reap and
	// unmount. This request acknowledges cleanup, never authorizes an export.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	raw, _ := json.Marshal(demoSnapshotClose{in.OperationID, in.TransferID})
	req, err := http.NewRequestWithContext(ctx, "POST", "http://control/demo-snapshot/close", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	client := c.httpClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return democlaim.ErrSnapshot
	}
	return nil
}

type demoSnapshotBody struct {
	body     io.ReadCloser
	c        *Client
	in       demoSnapshotRequest
	cancel   context.CancelFunc
	ctx      context.Context
	meta     democlaim.Snapshot
	hash     hash.Hash
	read     int64
	readErr  error
	once     sync.Once
	closeErr error
}

func (b *demoSnapshotBody) SnapshotMetadata() democlaim.Snapshot { return b.meta }
func (b *demoSnapshotBody) Read(p []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	n, err := b.body.Read(p)
	b.read += int64(n)
	b.hash.Write(p[:n])
	if b.read > b.meta.Bytes {
		err = democlaim.ErrSnapshot
	}
	if err == io.EOF && (b.read != b.meta.Bytes || hex.EncodeToString(b.hash.Sum(nil)) != b.meta.SHA256) {
		err = democlaim.ErrSnapshot
	}
	if err != nil {
		b.readErr = err
	}
	return n, err
}
func (b *demoSnapshotBody) Close() error {
	b.once.Do(func() {
		if b.ctx.Err() == nil && b.readErr == nil {
			_, b.closeErr = io.Copy(io.Discard, b)
		}
		if b.readErr != nil && b.readErr != io.EOF {
			b.closeErr = errors.Join(b.closeErr, b.readErr)
		}
		b.closeErr = errors.Join(b.closeErr, b.body.Close())
		b.cancel()
		b.closeErr = errors.Join(b.closeErr, b.c.closeDemoSnapshot(b.in))
	})
	return b.closeErr
}
