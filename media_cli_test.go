package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const mediaTestID = "3f9a0c2e7b1d4a6f8e0c2b4d6f8a0c1e"

func TestMediaConvertPrintsTheJob(t *testing.T) {
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.RequestURI() + " " + string(b)
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"`+mediaTestID+`","state":"queued","key":"uploads/a1b2.mov"}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	err := runMediaConvertWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop",
		map[string]string{"key": "uploads/a1b2.mov"}, false, &out)
	if err != nil {
		t.Fatal(err)
	}
	want := "id       " + mediaTestID + "\nstate    queued\nnext     carlos media status " + mediaTestID + " --app shop\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
	if got != `POST /api/cli/apps/bab/shop/media/conversions {"key":"uploads/a1b2.mov"}` {
		t.Fatalf("request: %s", got)
	}
}

func TestMediaConvertWaitPollsUntilDone(t *testing.T) {
	old := mediaPollEvery
	mediaPollEvery = time.Millisecond
	defer func() { mediaPollEvery = old }()
	var gets atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"x1","state":"queued"}`)
			return
		}
		if r.URL.Path != "/api/cli/apps/bab/shop/media/conversions/x1" {
			t.Errorf("path %s", r.URL.Path)
		}
		switch gets.Add(1) {
		case 1, 2:
			io.WriteString(w, `{"id":"x1","state":"running"}`)
		default:
			io.WriteString(w, `{"id":"x1","state":"done","source":{"duration_ms":102400,"width":1920,"height":1080},"outputs":[
{"key":"derived/uploads/a1b2.mov/e/video-720p/x/video.mp4","bytes":22440960,"width":1280,"height":720},
{"key":"derived/uploads/a1b2.mov/e/video-720p/x/video.m3u8","bytes":1126},
{"key":"derived/uploads/a1b2.mov/e/video-720p/x/poster.jpg","bytes":98304,"width":1280,"height":720}]}`)
		}
	}))
	defer ts.Close()
	var out bytes.Buffer
	if err := runMediaConvertWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop",
		map[string]string{"key": "uploads/a1b2.mov"}, true, &out); err != nil {
		t.Fatal(err)
	}
	want := "id       x1\nstate    queued\nstate    running\nstate    done\n" +
		"source   1m42s, 1920x1080\n" +
		"prefix   derived/uploads/a1b2.mov/e/video-720p/x/\n" +
		"output   video.mp4   21.4MB   1280x720\n" +
		"output   video.m3u8  1.1KB\n" +
		"output   poster.jpg  96.0KB   1280x720\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
	if gets.Load() != 3 {
		t.Fatalf("polled %d times, want 3", gets.Load())
	}
}

func TestMediaConvertWaitFailed(t *testing.T) {
	old := mediaPollEvery
	mediaPollEvery = time.Millisecond
	defer func() { mediaPollEvery = old }()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{"id":"x2","state":"running"}`)
			return
		}
		io.WriteString(w, `{"id":"x2","state":"failed","error":{"code":"no_video","message":"the file has no video track. convert it with the audio-aac preset"}}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	if err := runMediaConvertWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop",
		map[string]string{"key": "uploads/b7c1.mov"}, true, &out); !errors.Is(err, errMediaJobFailed) {
		t.Fatalf("err %v, want errMediaJobFailed", err)
	}
	want := "id       x2\nstate    running\nstate    failed (no_video)\nerror    the file has no video track. convert it with the audio-aac preset\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestMediaStatusFailedPrintsCodeAndMessage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"5e0b","state":"failed","error":{"code":"unsupported_container","message":"the file is not in a format conversion reads: MP4, MOV, 3GP, WebM or MKV, and for audio also MP3, WAV, FLAC or Ogg"}}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	if err := runMediaStatusWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "5e0b", &out); err != nil {
		t.Fatal(err)
	}
	want := "id       5e0b\nstate    failed (unsupported_container)\n" +
		"error    the file is not in a format conversion reads: MP4, MOV, 3GP, WebM or\n" +
		"         MKV, and for audio also MP3, WAV, FLAC or Ogg\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestMediaStatusAudioDone(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"a07e","state":"done","source":{"duration_ms":2890000},"outputs":[
{"key":"derived/u/c4d9.m4a/e/audio-aac/x/audio.mp4","bytes":46444339},
{"key":"derived/u/c4d9.m4a/e/audio-aac/x/peaks.json","bytes":3891}]}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	if err := runMediaStatusWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "a07e", &out); err != nil {
		t.Fatal(err)
	}
	want := "id       a07e\nstate    done\nsource   48m10s\nprefix   derived/u/c4d9.m4a/e/audio-aac/x/\n" +
		"output   audio.mp4   44.3MB\noutput   peaks.json  3.8KB\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestMediaConvertRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"class is short or long"}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	err := runMediaConvertWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", map[string]string{"key": "k"}, false, &out)
	if err == nil || !strings.Contains(err.Error(), "class is short or long") || out.Len() != 0 {
		t.Fatalf("err %v, out %q", err, out.String())
	}
}

func decodeMediaStatus(t *testing.T, js string) mediaSystemStatus {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/system/media" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, js)
	}))
	defer ts.Close()
	st, err := newTestSession(ts.URL).systemMediaStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestPrintSystemMedia(t *testing.T) {
	cases := []struct{ name, js, want string }{
		{"healthy", `{"configured":true,"region":"eu-west-1","image":{"digest":"sha256:9f2c4e1a7b3d0000000000000000","built_at":"2026-11-10T08:00:00Z","ffmpeg":"7.1.2","age_days":7},
"checks":{"video-720p/short":"ok","video-720p/long":"ok","audio-aac/short":"ok","audio-aac/long":"ok"},
"queued":{"short":3,"long":0},"running":{"short":2,"long":1},"done_24h":41,"failed_24h":0,"failed_by_code_24h":{}}`,
			"engine   configured in eu-west-1\n" +
				"image    sha256:9f2c4e1a7b3d, built 2026-11-10, ffmpeg 7.1.2\n" +
				"check    video-720p/short  ok\ncheck    video-720p/long   ok\ncheck    audio-aac/short   ok\ncheck    audio-aac/long    ok\n" +
				"queued   3 short, 0 long\nrunning  2 short, 1 long\ndone     41 in the last 24 hours\nfailed   0 in the last 24 hours\n"},
		{"stale and refused", `{"configured":true,"region":"eu-west-1","image":{"digest":"sha256:9f2c4e1a7b3d0000","built_at":"2026-10-01T00:00:00Z","ffmpeg":"7.1.2","age_days":47},
"checks":{"audio-aac/long":"refused: read_only","video-720p/short":"ok","video-720p/long":"ok","audio-aac/short":"ok"},
"queued":{"short":0,"long":0},"running":{"short":1,"long":0},"done_24h":12,"failed_24h":3,"failed_by_code_24h":{"engine_failed":1,"no_video":2}}`,
			"engine   configured in eu-west-1\n" +
				"image    sha256:9f2c4e1a7b3d, built 2026-10-01, ffmpeg 7.1.2\n" +
				"warning  the image is 47 days old. rebuild it and roll it out\n" +
				"check    video-720p/short  ok\ncheck    video-720p/long   ok\ncheck    audio-aac/short   ok\n" +
				"check    audio-aac/long    refused (read_only), so these jobs do not start\n" +
				"queued   0 short, 0 long\nrunning  1 short, 0 long\ndone     12 in the last 24 hours\nfailed   3 in the last 24 hours: no_video 2, engine_failed 1\n"},
		{"thirty days is not stale", `{"configured":true,"region":"r","image":{"digest":"sha256:abc","built_at":"2026-10-18T00:00:00Z","ffmpeg":"7","age_days":30},"checks":{},"queued":{},"running":{},"done_24h":0,"failed_24h":0}`,
			"engine   configured in r\nimage    sha256:abc, built 2026-10-18, ffmpeg 7\nqueued   0 short, 0 long\nrunning  0 short, 0 long\ndone     0 in the last 24 hours\nfailed   0 in the last 24 hours\n"},
		{"image unreadable, no age", `{"configured":true,"region":"r","image":{"digest":"sha256:abc","built_at":"","ffmpeg":"7","age_days":null},
"checks":{"image":"error: no build date","video-720p/short":"ok"},"queued":{},"running":{},"done_24h":0,"failed_24h":0}`,
			"engine   configured in r\nimage    sha256:abc, build date unknown, ffmpeg 7\n" +
				"check    image             could not be read (no build date), so these jobs wait\n" +
				"check    video-720p/short  ok\n" +
				"queued   0 short, 0 long\nrunning  0 short, 0 long\ndone     0 in the last 24 hours\nfailed   0 in the last 24 hours\n"},
		{"not configured", `{"configured":false,"region":"","image":{},"checks":{}}`, "engine   not configured\n"},
	}
	for _, c := range cases {
		var out bytes.Buffer
		printSystemMedia(&out, decodeMediaStatus(t, c.js))
		if out.String() != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, out.String(), c.want)
		}
	}
}

func TestMediaConvertWaitCancelled(t *testing.T) {
	old := mediaPollEvery
	mediaPollEvery = time.Hour
	defer func() { mediaPollEvery = old }()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"x3","state":"queued"}`)
	}))
	defer ts.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	err := runMediaConvertWith(ctx, newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", map[string]string{"key": "k"}, true, &out)
	if err == nil {
		t.Fatal("a cancelled wait returned nil")
	}
}

func TestMediaConvertWaitToleratesPollErrors(t *testing.T) {
	old := mediaPollEvery
	mediaPollEvery = time.Millisecond
	defer func() { mediaPollEvery = old }()
	run := func(failures int) (string, error) {
		var gets atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				io.WriteString(w, `{"id":"x4","state":"queued"}`)
				return
			}
			if int(gets.Add(1)) <= failures {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			io.WriteString(w, `{"id":"x4","state":"done"}`)
		}))
		defer ts.Close()
		var out bytes.Buffer
		err := runMediaConvertWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", map[string]string{"key": "k"}, true, &out)
		return out.String(), err
	}
	if out, err := run(3); err != nil || out != "id       x4\nstate    queued\nstate    done\n" {
		t.Fatalf("three failed polls: %v\n%s", err, out)
	}
	if _, err := run(4); err == nil {
		t.Fatal("four failed polls in a row did not give up")
	}
}

func TestMediaStatusNotFound(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()
	var out bytes.Buffer
	if err := runMediaStatusWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "nope", &out); err == nil || out.Len() != 0 {
		t.Fatalf("err %v, out %q", err, out.String())
	}
}

func TestPrintSystemMediaOddChecks(t *testing.T) {
	st := decodeMediaStatus(t, `{"configured":true,"region":"r","image":{"digest":"sha256:abc","built_at":"2026-10-18T00:00:00Z","ffmpeg":"7","age_days":1},
"checks":{"video-720p/short":"error: timeout","zzz/new":"ok","aaa/new":"refused: read_only"},"queued":{},"running":{},"done_24h":0,"failed_24h":0}`)
	var out bytes.Buffer
	printSystemMedia(&out, st)
	want := "check    video-720p/short  could not be read (timeout), so these jobs wait\n" +
		"check    aaa/new           refused (read_only), so these jobs do not start\n" +
		"check    zzz/new           ok\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("got:\n%s", out.String())
	}
}
