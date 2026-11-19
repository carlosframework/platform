//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// TestSelftestReal runs both selftests on the real ffmpeg (skipped
// without it, realConfig): every case PASS.
func TestSelftestReal(t *testing.T) {
	real := realConfig(t)
	for _, kind := range []string{SelftestVideo, SelftestAudio} {
		t.Run(kind, func(t *testing.T) {
			cfg := real
			cfg.Scratch = t.TempDir()
			cfg.tlsRoots = selftestIssuerRoots(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			var out bytes.Buffer
			err := Selftest(ctx, cfg, kind, &out)
			t.Logf("%s", out.String())
			if err != nil || strings.Count(out.String(), "PASS ") != len(selftestCases[kind])+1 {
				t.Fatalf("Selftest(%s): %v\n%s", kind, err, out.String())
			}
		})
	}
}

// TestSelftestFailsEachCase: with an ffmpeg that fails, every case is
// one FAIL line naming it, and Selftest answers an error; an unknown
// kind is an error with nothing printed.
func TestSelftestFailsEachCase(t *testing.T) {
	needChildren(t)
	cfg, _ := fakeConfig(t, "fail")
	cfg.tlsRoots = selftestIssuerRoots(t)
	var out bytes.Buffer
	if err := Selftest(context.Background(), cfg, SelftestAudio, &out); err == nil {
		t.Fatal("Selftest passed on a failing ffmpeg")
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1+len(selftestCases[SelftestAudio]) || lines[0] != "PASS tls-roots" {
		t.Fatalf("%d lines\n%s", len(lines), out.String())
	}
	for i, c := range selftestCases[SelftestAudio] {
		if lines[i+1] != "FAIL "+c.name+": ffmpeg could not make the source: unreadable" {
			t.Errorf("line %q", lines[i])
		}
	}
	out.Reset()
	if err := Selftest(context.Background(), cfg, "both", &out); err == nil || out.Len() != 0 {
		t.Fatalf("an unknown kind: %v %q", err, out.String())
	}
}

// TestSelftestStoreHoldsThePresignedContract: the selftest's store
// answers only what it signed: another query, a missing or changed
// signed header, another method: 403, recorded; a second PUT to a key:
// 412; the source's GET with its If-Match: 200 and the bytes.
func TestSelftestStoreHoldsThePresignedContract(t *testing.T) {
	s, err := newSelftestStore()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec, p, err := s.job(media.PresetVideo720p, []byte("source bytes"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	do := func(method string, tr media.Transfer, header map[string]string, body string) int {
		req, err := http.NewRequest(method, p.Transfers.URL(tr), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	src := p.Transfers.Source
	if got := do(http.MethodGet, src, src.Header, ""); got != http.StatusOK {
		t.Fatalf("signed GET = %d", got)
	}
	out := p.Transfers.Outputs[0]
	if got := do(http.MethodPut, out, out.Header, "video"); got != http.StatusOK {
		t.Fatalf("signed PUT = %d", got)
	}
	if got := do(http.MethodPut, out, out.Header, "again"); got != http.StatusPreconditionFailed {
		t.Fatalf("second PUT = %d", got)
	}
	if string(s.object(exec, "video.mp4")) != "video" {
		t.Fatal("the PUT was not stored")
	}
	tampered := src
	tampered.Query += "&extra=1"
	for _, c := range []struct {
		method string
		tr     media.Transfer
		header map[string]string
	}{
		{http.MethodGet, tampered, src.Header},
		{http.MethodGet, src, nil},
		{http.MethodGet, src, map[string]string{"If-Match": `"other"`}},
		{http.MethodPut, src, src.Header},
		{http.MethodPut, p.Transfers.Outputs[1], map[string]string{"Content-Type": "text/plain", "If-None-Match": "*"}},
	} {
		if got := do(c.method, c.tr, c.header, ""); got != http.StatusForbidden {
			t.Errorf("%s %+v: %d, want 403", c.method, c.header, got)
		}
	}
	if len(s.problems()) != 5 {
		t.Fatalf("problems %q", s.problems())
	}
}

// jpegOf is a w x h JPEG.
func jpegOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestCheckVideoGeometry: the selftest holds the outputs to the target
// size as encoded. An oversized 1920x1080 video, or poster, FAILs; so
// do a rotation left to apply, non-square pixels, a codec other than
// h264 and a poster that is not a JPEG.
func TestCheckVideoGeometry(t *testing.T) {
	ok := probeFacts{VideoCodec: "h264", Width: 1280, Height: 720, SARNum: 1, SARDen: 1}
	good := jpegOf(t, 1280, 720)
	if err := checkVideoGeometry(1280, 720, ok, good); err != nil {
		t.Fatalf("the right size: %v", err)
	}
	with := func(f func(*probeFacts)) probeFacts { o := ok; f(&o); return o }
	for name, c := range map[string]struct {
		out    probeFacts
		poster []byte
	}{
		"an oversized 1920x1080 video":  {with(func(o *probeFacts) { o.Width, o.Height = 1920, 1080 }), good},
		"an oversized 1920x1080 poster": {ok, jpegOf(t, 1920, 1080)},
		"a rotation left to apply":      {with(func(o *probeFacts) { o.Width, o.Height, o.Rotation = 720, 1280, -90 }), good},
		"non-square pixels":             {with(func(o *probeFacts) { o.SARNum, o.SARDen = 4, 3 }), good},
		"not h264":                      {with(func(o *probeFacts) { o.VideoCodec = "hevc" }), good},
		"a poster that is no JPEG":      {ok, []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0}},
	} {
		if err := checkVideoGeometry(1280, 720, c.out, c.poster); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}
