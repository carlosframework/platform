package mediahandler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// collectedFile writes data to a new file named name and opens it, as
// collect answers an output.
func collectedFile(t *testing.T, name string, data []byte) collected {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return collected{Name: name, File: f, Size: int64(len(data))}
}

// uploadVideo uploads data as video.mp4 with h's first output transfer.
func (h *harness) uploadVideo(t *testing.T, p media.Payload, data []byte) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return upload(ctx, h.cfg.withDefaults(), p, p.Transfers.Outputs[0], collectedFile(t, "video.mp4", data))
}

// firstPut answers v to the first PUT and nothing special after.
func firstPut(v int) func(int) int {
	return func(n int) int {
		if n == 1 {
			return v
		}
		return 0
	}
}

func puts(rs []s3Request) []s3Request {
	var out []s3Request
	for _, r := range rs {
		if r.Method == "PUT" {
			out = append(out, r)
		}
	}
	return out
}

// TestUploadSendsTheSignedHeaders: one PUT of the output's path with its
// presigned query (the server refuses any other), its signed
// Content-Type and If-None-Match exactly, the file's size as
// Content-Length (never chunked), Accept-Encoding: identity, and the
// bytes of the open file, even once its path names another file. The
// answer is the MD5 of the bytes sent, which is the store's ETag.
func TestUploadSendsTheSignedHeaders(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	data := randomBytes(t, 300<<10)
	c := collectedFile(t, "video.mp4", data)
	// The path now names other bytes: the upload reads the descriptor.
	other := filepath.Join(filepath.Dir(c.File.Name()), "other")
	if err := os.WriteFile(other, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, c.File.Name()); err != nil {
		t.Fatal(err)
	}
	etag, err := upload(context.Background(), h.cfg.withDefaults(), p, p.Transfers.Outputs[0], c)
	if err != nil {
		t.Fatalf("upload: %s", codeOf(err))
	}
	h.s.CheckClean(t)
	rs := h.s.Requests()
	if len(rs) != 1 {
		t.Fatalf("%d requests, want 1", len(rs))
	}
	r := rs[0]
	if r.Method != "PUT" || r.Path != outPrefix+"video.mp4" || r.ContentLength != int64(len(data)) {
		t.Fatalf("request %s %s length %d", r.Method, r.Path, r.ContentLength)
	}
	if r.Header.Get("Content-Type") != "video/mp4" || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Accept-Encoding") != "identity" {
		t.Fatalf("headers %v", r.Header)
	}
	if len(r.Header.Values("Transfer-Encoding")) != 0 {
		t.Fatalf("a chunked PUT: %v", r.Header)
	}
	got, _ := h.s.Object(outPrefix + "video.mp4")
	if !bytes.Equal(got, data) {
		t.Fatalf("the store holds %d bytes, not the file's %d", len(got), len(data))
	}
	if etag != md5hex(data) || etag != h.s.ETagOf(outPrefix+"video.mp4") {
		t.Fatalf("etag %q, want the MD5 of the bytes sent, %q, which the store also answers", etag, md5hex(data))
	}
}

// TestUploadSecondPutRefused: spec §9, the store already holds the key
// when the first attempt is made, so it answers 412: engine_failed,
// with one PUT and the held object untouched.
func TestUploadSecondPutRefused(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	h.s.Hold(outPrefix+"video.mp4", []byte("held"))
	_, err := h.uploadVideo(t, p, randomBytes(t, 4096))
	if codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("upload = %s, want engine_failed", codeOf(err))
	}
	if n := len(puts(h.s.Requests())); n != 1 {
		t.Fatalf("%d PUTs, want 1", n)
	}
	if got, _ := h.s.Object(outPrefix + "video.mp4"); string(got) != "held" {
		t.Fatal("the held object was replaced")
	}
}

// TestUploadRetryAfterTransportError: a PUT the store committed and the
// connection then lost is made again; that attempt's 412 is taken as
// this upload's own object, answered with the MD5 of the bytes sent
// (the console checks it against the object: TestUploadRetryAcceptsOnlyItsOwnMD5).
// A PUT cut before the commit, or a 409 (ConditionalRequestConflict),
// 500 or 503, is made again and its 200 answers the same MD5. Each retry
// waits resumeDelay.
func TestUploadRetryAfterTransportError(t *testing.T) {
	for _, c := range []struct {
		name     string
		first    int
		retry412 bool
	}{
		{"cut after the commit", dropAfterCommit, true},
		{"cut before the commit", dropConnection, false},
		{"409", http.StatusConflict, false},
		{"503", http.StatusServiceUnavailable, false},
		{"500", http.StatusInternalServerError, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, nil, mib)
			h.s.OnPut = func(n int) int {
				if n == 1 {
					return c.first
				}
				return 0
			}
			data := randomBytes(t, 64<<10)
			etag, err := h.uploadVideo(t, p, data)
			if err != nil {
				t.Fatalf("upload: %s", codeOf(err))
			}
			if etag != md5hex(data) {
				t.Fatalf("etag %q, want the MD5 of the bytes sent", etag)
			}
			rs := puts(h.s.Requests())
			if len(rs) != 2 {
				t.Fatalf("%d PUTs, want 2", len(rs))
			}
			if c.retry412 != (rs[1].Status == http.StatusPreconditionFailed) {
				t.Fatalf("the retry got %d", rs[1].Status)
			}
			if got, _ := h.s.Object(outPrefix + "video.mp4"); !bytes.Equal(got, data) {
				t.Fatal("the store does not hold the file")
			}
			if d := h.Delays(); len(d) != 1 || d[0] != time.Second {
				t.Fatalf("delays %v, want [1s]", d)
			}
			h.s.CheckClean(t)
		})
	}
}

// TestUploadRetryAcceptsOnlyItsOwnMD5 (Astra P1): the first PUT commits,
// its answer is lost, and the app's own credentials put other bytes of
// the same length at the key before the retry, which meets 412. The
// upload still answers the MD5 of the bytes it sent, never the store's
// ETag, so the result reports an ETag the object's HEAD does not have,
// and the console fails the job (mediajobs TestOutputSwappedAfterALostAnswerFails).
func TestUploadRetryAcceptsOnlyItsOwnMD5(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	h.s.OnPut = func(n int) int {
		if n == 1 {
			return swapAfterCommit
		}
		return 0
	}
	data := randomBytes(t, 64<<10)
	etag, err := h.uploadVideo(t, p, data)
	if err != nil {
		t.Fatalf("upload: %s", codeOf(err))
	}
	held, _ := h.s.Object(outPrefix + "video.mp4")
	if len(held) != len(data) || bytes.Equal(held, data) {
		t.Fatal("the store does not hold other bytes of the same length")
	}
	if etag != md5hex(data) || etag == h.s.ETagOf(outPrefix+"video.mp4") {
		t.Fatalf("reported %q; the bytes sent hash to %q and the store's object is %q", etag, md5hex(data), h.s.ETagOf(outPrefix+"video.mp4"))
	}
	if rs := puts(h.s.Requests()); len(rs) != 2 || rs[1].Status != http.StatusPreconditionFailed {
		t.Fatalf("PUTs %+v, want a cut one and a 412", rs)
	}
}

// TestUploadRefusesOtherBytes: a 200 whose ETag is not the MD5 of the
// bytes sent means the store holds something else: engine_failed.
func TestUploadRefusesOtherBytes(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	h.s.OnPut = func(int) int { return wrongETag }
	if _, err := h.uploadVideo(t, p, randomBytes(t, 4096)); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("upload = %s, want engine_failed", codeOf(err))
	}
	if n := len(puts(h.s.Requests())); n != 1 {
		t.Fatalf("%d PUTs, want 1", n)
	}
}

// TestUploadStalledAnswerBody (Astra P2): a store that sends 200 and its
// headers, announcing a body, then sends none of it does not hold the
// upload: the body is closed unread.
func TestUploadStalledAnswerBody(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	h.s.OnPut = func(int) int { return stallBody }
	data := randomBytes(t, 4096)
	start := time.Now()
	etag, err := h.uploadVideo(t, p, data) // 20 s bound
	if err != nil || etag != md5hex(data) {
		t.Fatalf("upload = %q, %s", etag, codeOf(err))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the upload took %v over a stalled answer", d)
	}
}

// TestUploadIdleAttemptIsBroken (Astra P2): an attempt the store does
// not answer ends when the per-read idle timer (idleTimeout, as
// the download's) fires, and is made again.
func TestUploadIdleAttemptIsBroken(t *testing.T) {
	h := newHarness(t)
	fi := &fakeIdle{}
	h.cfg.idle = fi.new
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	h.s.OnPut = func(n int) int {
		if n == 1 {
			return holdPut
		}
		return 0
	}
	go func() {
		<-h.s.Held
		fi.stall()
	}()
	data := randomBytes(t, 4096)
	etag, err := h.uploadVideo(t, p, data)
	if err != nil || etag != md5hex(data) {
		t.Fatalf("upload = %q, %s", etag, codeOf(err))
	}
	if n := len(puts(h.s.Requests())); n != 2 {
		t.Fatalf("%d PUTs, want 2", n)
	}
	fi.mu.Lock()
	defer fi.mu.Unlock()
	if len(fi.durations) == 0 {
		t.Fatal("no idle timer")
	}
	for _, d := range fi.durations {
		if d != idleTimeout {
			t.Errorf("idle timer of %v, want %v", d, idleTimeout)
		}
	}
}

// TestUploadIdleTimerFollowsTheBody: the idle timer is armed for the
// attempt and again on every read of the body, so a large upload that
// keeps moving is never cut, however long it takes.
func TestUploadIdleTimerFollowsTheBody(t *testing.T) {
	h := newHarness(t)
	fi := &fakeIdle{}
	h.cfg.idle = fi.new
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	if _, err := h.uploadVideo(t, p, randomBytes(t, 4*mib)); err != nil {
		t.Fatalf("upload: %s", codeOf(err))
	}
	fi.mu.Lock()
	defer fi.mu.Unlock()
	// 4 MiB is read in many pieces (Go copies a body 32 KiB at a time).
	if fi.resets < 16 {
		t.Fatalf("the idle timer was armed %d times for a 4 MiB body", fi.resets)
	}
}

// TestUploadGivesUpAfterTwoRetries: three broken attempts, then
// engine_failed, with no fourth.
func TestUploadGivesUpAfterTwoRetries(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	h.s.OnPut = func(int) int { return dropConnection }
	if _, err := h.uploadVideo(t, p, randomBytes(t, 4096)); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("upload = %s, want engine_failed", codeOf(err))
	}
	if n := len(puts(h.s.Requests())); n != 3 {
		t.Fatalf("%d PUTs, want 3", n)
	}
	if d := h.Delays(); len(d) != 2 || d[0] != time.Second || d[1] != 2*time.Second {
		t.Fatalf("delays %v, want [1s 2s]", d)
	}
}

// TestUploadExpiry: no attempt begins at or after the expiry (none at
// all, or no retry once the wait crosses it), and a 403 is the grant's
// end: errGrantExpired each time.
func TestUploadExpiry(t *testing.T) {
	t.Run("at the expiry", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, nil, mib)
		h.clock.Set(h.s.expiry)
		if _, err := h.uploadVideo(t, p, randomBytes(t, 64)); codeOf(err) != "errGrantExpired" {
			t.Fatalf("upload = %s", codeOf(err))
		}
		if n := len(h.s.Requests()); n != 0 {
			t.Fatalf("%d requests, want none", n)
		}
	})
	// A 403 is the grant's end only within a minute of the expiry;
	// earlier it is the store refusing this writer: engine_failed
	// (storeDenied), so the failure result is still attempted.
	for _, c := range []struct {
		name   string
		before time.Duration
		want   string
	}{
		{"403 an hour before the expiry", time.Hour, media.CodeEngineFailed},
		{"403 61 s before the expiry", 61 * time.Second, media.CodeEngineFailed},
		{"403 60 s before the expiry", 60 * time.Second, "errGrantExpired"},
		{"403 1 s before the expiry", time.Second, "errGrantExpired"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, nil, mib)
			h.s.OnPut = func(int) int {
				h.clock.Set(h.s.expiry.Add(-c.before))
				return http.StatusForbidden
			}
			_, err := h.uploadVideo(t, p, randomBytes(t, 64))
			if codeOf(err) != c.want {
				t.Fatalf("upload = %s, want %s", codeOf(err), c.want)
			}
			var denied storeDenied
			if c.want == media.CodeEngineFailed && !errors.As(err, &denied) {
				t.Fatalf("upload = %T, want storeDenied", err)
			}
			if n := len(h.s.Requests()); n != 1 {
				t.Fatalf("%d requests, want 1", n)
			}
		})
	}
	t.Run("expired during the retry wait", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, nil, mib)
		h.s.OnPut = func(int) int { return dropConnection }
		h.onWait = func() { h.clock.Set(h.s.expiry) }
		if _, err := h.uploadVideo(t, p, randomBytes(t, 64)); codeOf(err) != "errGrantExpired" {
			t.Fatalf("upload = %s", codeOf(err))
		}
		if n := len(h.s.Requests()); n != 1 {
			t.Fatalf("%d requests, want 1", n)
		}
	})
}

// TestUploadOtherStatuses: any other answer is engine_failed at once,
// a redirect included: never followed (Go's client would follow a
// 301, 302 or 303 to a PUT as a GET of the Location).
func TestUploadOtherStatuses(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusNotImplemented,
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, nil, mib)
			h.s.OnPut = func(int) int { return status }
			if _, err := h.uploadVideo(t, p, randomBytes(t, 64)); codeOf(err) != media.CodeEngineFailed {
				t.Fatalf("upload = %s", codeOf(err))
			}
			if n := len(h.s.Requests()); n != 1 {
				t.Fatalf("%d requests, want 1", n)
			}
		})
	}
}

// TestUploadRefusesAMismatch: a file under another name than its
// transfer's, or an empty one, is engine_failed before any request.
func TestUploadRefusesAMismatch(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	cfg := h.cfg.withDefaults()
	if _, err := upload(context.Background(), cfg, p, p.Transfers.Outputs[1], collectedFile(t, "video.mp4", []byte("x"))); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("upload under another name = %s", codeOf(err))
	}
	empty := collectedFile(t, "video.mp4", []byte("x"))
	empty.Size = 0
	if _, err := upload(context.Background(), cfg, p, p.Transfers.Outputs[0], empty); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("upload of nothing = %s", codeOf(err))
	}
	if n := len(h.s.Requests()); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
}

// TestWriteResult: the result is one create-only PUT of its JSON to the
// result transfer, which media.ParseResult reads back; a second write
// meets the first (412 on its first attempt): engine_failed.
func TestWriteResult(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetAudioAAC, nil, mib)
	cfg := h.cfg.withDefaults()
	r := media.Result{V: media.ResultVersion, Execution: testExec, Error: media.CodeNoAudio}
	if err := writeResult(context.Background(), cfg, p, r); err != nil {
		t.Fatalf("writeResult: %s", codeOf(err))
	}
	b, ok := h.s.Object(resultPath)
	if !ok {
		t.Fatal("no result object")
	}
	got, err := media.ParseResult(b, testExec, media.PresetAudioAAC)
	if err != nil || got.Error != media.CodeNoAudio {
		t.Fatalf("result %+v, %v", got, err)
	}
	rs := h.s.Requests()
	if len(rs) != 1 || rs[0].Header.Get("Content-Type") != "application/json" || rs[0].ContentLength != int64(len(b)) {
		t.Fatalf("requests %+v", rs)
	}
	if err := writeResult(context.Background(), cfg, p, r); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("second writeResult = %s, want engine_failed", codeOf(err))
	}
	h.s.CheckClean(t)

	// A result the console would not read (over media.MaxResultBytes)
	// is never sent.
	big := media.Result{V: media.ResultVersion, Execution: testExec}
	for len(big.Outputs)*64 <= media.MaxResultBytes {
		big.Outputs = append(big.Outputs, media.OutputFact{Name: "video.mp4", Bytes: 1, ETag: strings.Repeat("e", 32)})
	}
	before := len(h.s.Requests())
	if err := writeResult(context.Background(), cfg, p, big); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("an oversized result: %s, want engine_failed", codeOf(err))
	}
	if n := len(h.s.Requests()) - before; n != 0 {
		t.Fatalf("an oversized result made %d requests", n)
	}
}

// TestUploadNeverLogsTransfers: across every way an upload or the
// result's PUT ends, no log line and no error carries a signature, the
// token, an X-Amz parameter, the store's address or the source key
// (preflight F6).
func TestUploadNeverLogsTransfers(t *testing.T) {
	setups := map[string]func(h *harness){
		"ok":          func(h *harness) {},
		"held":        func(h *harness) { h.s.Hold(outPrefix+"video.mp4", []byte("x")) },
		"cut":         func(h *harness) { h.s.OnPut = firstPut(dropAfterCommit) },
		"broken":      func(h *harness) { h.s.OnPut = func(int) int { return dropConnection } },
		"denied":      func(h *harness) { h.s.OnPut = func(int) int { return http.StatusForbidden } },
		"swapped":     func(h *harness) { h.s.OnPut = firstPut(swapAfterCommit) },
		"other bytes": func(h *harness) { h.s.OnPut = func(int) int { return wrongETag } },
		"redirect":    func(h *harness) { h.s.OnPut = func(int) int { return http.StatusTemporaryRedirect } },
		"unreachable": func(h *harness) { h.s.srv.Close() },
	}
	checked := 0
	for name, setup := range setups {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, nil, mib)
		secrets := h.s.secrets()
		setup(h)
		_, err := h.uploadVideo(t, p, randomBytes(t, 256))
		werr := writeResult(context.Background(), h.cfg.withDefaults(), p, media.Result{V: 1, Execution: testExec, Error: media.CodeUnreadable})
		lines := h.Logs()
		for _, e := range []error{err, werr} {
			if e != nil {
				lines = append(lines, e.Error(), fmt.Sprintf("%+v", e))
			}
		}
		for _, line := range lines {
			for _, s := range secrets {
				if strings.Contains(line, s) {
					t.Errorf("%s: %q contains %q", name, line, s)
				}
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("nothing was checked")
	}
}

// TestUnquoteETag: a strong ETag loses its quotes; anything else is "".
func TestUnquoteETag(t *testing.T) {
	for in, want := range map[string]string{
		`"9b2cf535f27731c974343645a3985328"`: "9b2cf535f27731c974343645a3985328",
		`"abc-2"`:                            "abc-2",
		``:                                   "",
		`""`:                                 "",
		`abc`:                                "",
		`W/"abc"`:                            "",
		`"a"b"`:                              "",
		"\"a\nb\"":                           "",
		`"a b"`:                              "",
		`"` + strings.Repeat("a", 257) + `"`: "",
	} {
		if got := unquoteETag(in); got != want {
			t.Errorf("unquoteETag(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestParseVersion: ffmpeg -version's first line names the version;
// anything else, or a version with other characters, is "".
func TestParseVersion(t *testing.T) {
	for in, want := range map[string]string{
		"ffmpeg version 7.1.5-0+deb13u1 Copyright (c) 2000-2025 the FFmpeg developers\nbuilt with gcc\n": "7.1.5-0+deb13u1",
		"ffmpeg version n7.1 Copyright":             "n7.1",
		"ffmpeg version 7.1":                        "7.1",
		"ffprobe version 7.1 Copyright":             "",
		"ffmpeg version":                            "",
		"\nffmpeg version 7.1":                      "",
		"ffmpeg version 7.1<script> Copyright":      "",
		"ffmpeg version " + strings.Repeat("7", 65): "",
	} {
		if got := parseVersion([]byte(in)); got != want {
			t.Errorf("parseVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDiskIsFull: under 16 MiB available, or 64 free inodes, is full.
func TestDiskIsFull(t *testing.T) {
	for _, c := range []struct {
		bavail, bsize, files, ffree uint64
		want                        bool
	}{
		{0, 4096, 1000, 1000, true},
		{4095, 4096, 1000, 1000, true},  // 16 MiB less one block
		{4096, 4096, 1000, 1000, false}, // 16 MiB
		{1 << 30, 4096, 1000, 63, true},
		{1 << 30, 4096, 1000, 64, false},
		{1 << 30, 4096, 0, 0, false}, // no inode limit
		{0, 0, 0, 0, false},          // no block size: unknown
	} {
		if got := diskIsFull(c.bavail, c.bsize, c.files, c.ffree); got != c.want {
			t.Errorf("diskIsFull(%d, %d, %d, %d) = %t", c.bavail, c.bsize, c.files, c.ffree, got)
		}
	}
}

// TestOutputBounds: the media file is bounded by the job's limit and
// never past media.MaxPutBytes; the rest by their fixed bounds.
func TestOutputBounds(t *testing.T) {
	p := media.Payload{Limits: media.JobLimits{OutputBytes: 1 << 20}}
	b := outputBounds(p)
	if b["video.mp4"] != 1<<20 || b["audio.mp4"] != 1<<20 || b["video.m3u8"] != 4<<20 || b["audio.m3u8"] != 4<<20 || b["poster.jpg"] != 16<<20 || b["peaks.json"] != 64<<10 {
		t.Fatalf("bounds %v", b)
	}
	for _, o := range []int64{0, -1, media.MaxPutBytes + 1} {
		p.Limits.OutputBytes = o
		if got := outputBounds(p)["video.mp4"]; got != media.MaxPutBytes {
			t.Errorf("OutputBytes %d: video.mp4 bound %d, want MaxPutBytes", o, got)
		}
	}
}

// TestResultCodecsMatchTheChecks: every codec name check accepts passes
// the console's ParseResult as a source codec, and one it refuses does
// not (media's resultVideoCodecs and resultAudioCodecs, Task 6 fix 1).
func TestResultCodecsMatchTheChecks(t *testing.T) {
	result := func(video, audio string) []byte {
		r := media.Result{V: media.ResultVersion, Execution: testExec, FFmpeg: "7.1.5-0+deb13u1",
			Source: &media.SourceFacts{DurationMS: 1000, Width: 1920, Height: 1080, VideoCodec: video, AudioCodec: audio}}
		for i, n := range media.OutputNames(media.PresetVideo720p) {
			o := media.OutputFact{Name: n, Bytes: 1, ETag: md5hex([]byte{byte(i)}), ContentType: media.ContentType(n)}
			if n != "video.m3u8" {
				o.Width, o.Height = 1280, 720
			}
			r.Outputs = append(r.Outputs, o)
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name := range videoCodecs {
		if _, err := media.ParseResult(result(name, "aac"), testExec, media.PresetVideo720p); err != nil {
			t.Errorf("video codec %s: %v", name, err)
		}
	}
	for name := range audioCodecs {
		if _, err := media.ParseResult(result("h264", name), testExec, media.PresetVideo720p); err != nil {
			t.Errorf("audio codec %s: %v", name, err)
		}
	}
	for _, c := range [][2]string{{"mjpeg", "aac"}, {"h264", "pcm_s16le_planar"}, {"h264", "<b>x</b>"}} {
		if _, err := media.ParseResult(result(c[0], c[1]), testExec, media.PresetVideo720p); err == nil {
			t.Errorf("codecs %q accepted", c)
		}
	}
}

// gateReader returns its data in one Read, but only after it has said
// so on entered and been let go on release.
type gateReader struct {
	data             []byte
	entered, release chan struct{}
}

func (g *gateReader) Read(p []byte) (int, error) {
	close(g.entered)
	<-g.release
	n := copy(p, g.data)
	return n, io.EOF
}

// TestSentBodySealWaitsForAReadInProgress (Task 6 fix 2, Astra P2): a
// Read in progress when the transport closes the body and seal begins
// is waited for and counted; a Read begun after seal is rejected and
// counts nothing. Deterministic: the Read is held inside the reader
// until seal has started; were seal not to wait, it would answer the
// hash of nothing. Run under -race (the fix's report: 200 times).
func TestSentBodySealWaitsForAReadInProgress(t *testing.T) {
	data := randomBytes(t, 4096)
	g := &gateReader{data: data, entered: make(chan struct{}), release: make(chan struct{})}
	b := newSentBody(g, &fakeIdleTimer{fi: &fakeIdle{}, f: func() {}})

	readDone := make(chan int, 1)
	go func() {
		n, _ := b.Read(make([]byte, len(data)))
		readDone <- n
	}()
	<-g.entered // the Read is in progress, counted in b.reading
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	sealed := make(chan string, 1)
	go func() { sealed <- b.seal(int64(len(data))) }()
	// Wait until seal has begun (sealed set, under mu) before letting
	// the Read finish: a seal that did not wait would by then have
	// answered the hash of nothing.
	for {
		b.mu.Lock()
		begun := b.sealed
		b.mu.Unlock()
		if begun {
			break
		}
		runtime.Gosched()
	}
	select {
	case got := <-sealed:
		t.Fatalf("seal answered %q while a Read was in progress", got)
	default:
	}
	close(g.release)
	if n := <-readDone; n != len(data) {
		t.Fatalf("Read = %d", n)
	}
	if got := <-sealed; got != md5hex(data) {
		t.Fatalf("seal = %q, want the MD5 of the read in progress, %q", got, md5hex(data))
	}
	// A Read begun after seal is rejected and changes nothing.
	if n, err := b.Read(make([]byte, 16)); n != 0 || !errors.Is(err, errBodySealed) {
		t.Fatalf("a Read after seal = %d, %v", n, err)
	}
	if got := b.seal(int64(len(data))); got != md5hex(data) {
		t.Fatalf("a second seal = %q", got)
	}
	// Short of the size, seal answers "": the caller hashes afresh.
	short := newSentBody(bytes.NewReader(data[:10]), &fakeIdleTimer{fi: &fakeIdle{}, f: func() {}})
	if _, err := io.ReadAll(short); err != nil {
		t.Fatal(err)
	}
	if got := short.seal(int64(len(data))); got != "" {
		t.Fatalf("seal of a partial body = %q", got)
	}
}
