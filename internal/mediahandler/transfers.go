package mediahandler

import (
	"context"
	"errors"
	"os"

	"github.com/carlosframework/platform/internal/media"
)

// Download is the handler's source download, for the storage adapters'
// contract tests: internal/mediaaws runs it against a real S3-compatible
// server on URLs rebuilt from the compact payload.
func Download(ctx context.Context, cfg Config, p media.Payload, dst string) error {
	return download(ctx, cfg.withDefaults(), p, dst)
}

// Upload is the handler's create-only output PUT of the file at path with
// transfer t, for the same tests. It answers the MD5 of the bytes sent.
func Upload(ctx context.Context, cfg Config, p media.Payload, t media.Transfer, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	return upload(ctx, cfg.withDefaults(), p, t, collected{Name: t.Name, File: f, Size: fi.Size()})
}

// TransferCode is the job error code a Download or Upload failed with: one
// of media.HandlerCodes, media.CodeGrantExpired, or "" for any other error.
func TransferCode(err error) string {
	if errors.Is(err, errGrantExpired) {
		return media.CodeGrantExpired
	}
	var j jobError
	if errors.As(err, &j) {
		return j.code
	}
	return ""
}
