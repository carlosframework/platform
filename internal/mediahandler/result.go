package mediahandler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/media"
)

// writeResult PUTs r, as JSON, to the payload's result transfer
// (create-only, like the outputs: put's rules). A result over
// media.MaxResultBytes, which the console would not read, is never
// sent: engine_failed.
func writeResult(ctx context.Context, cfg Config, p media.Payload, r media.Result) error {
	b, err := json.Marshal(r)
	if err != nil || len(b) > media.MaxResultBytes {
		// engine.result.unmarshalable (approved, Luna pass 5).
		cfg.Logf("codec: the result cannot be written as at most %d bytes of JSON", media.MaxResultBytes)
		return jobError{media.CodeEngineFailed}
	}
	_, err = put(ctx, cfg, p, p.Transfers.Result, "the result", int64(len(b)), func() io.Reader { return bytes.NewReader(b) })
	return err
}

// versionOutputBytes is the most of ffmpeg -version's output kept.
const versionOutputBytes = 4 << 10

// ffmpegVersion is the version ffmpeg -version names on its first line,
// "ffmpeg version <v> Copyright …", for the result (spec §5.2). The
// binary is the image's own, run as every other ffmpeg is (runChild),
// on no input. A run that fails, or a line that is not that shape, or a
// version of anything but letters, digits and ".+~:_-" (at most 64),
// gives "" (the result then names none), logged; only ctx ending is an
// error.
func ffmpegVersion(ctx context.Context, cfg Config) (string, error) {
	out := &capBuffer{max: versionOutputBytes}
	_, err := runChildTo(ctx, cfg, cfg.FFmpeg, []string{"-hide_banner", "-version"}, filepath.Join(cfg.Scratch, "tmp"), out)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	v := ""
	if err == nil {
		v = parseVersion(out.buf.Bytes())
	}
	if v == "" {
		// engine.version.unknown (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg's version cannot be read; the result names none")
	}
	return v, nil
}

// parseVersion reads "ffmpeg version <v> …" from b's first line; "" if
// it is not that, or v is not a plain version.
func parseVersion(b []byte) string {
	line, _, _ := bytes.Cut(b, []byte{'\n'})
	fields := strings.Fields(string(line))
	if len(fields) < 3 || fields[0] != "ffmpeg" || fields[1] != "version" {
		return ""
	}
	v := fields[2]
	if len(v) > 64 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(".+~:_-", c) >= 0) {
			return ""
		}
	}
	return v
}
