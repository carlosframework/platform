package mediahandler

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/media"
)

// writePlaylist writes the HLS version 7 VOD playlist over one
// fragmented MP4, name, as byte ranges (spec §5.1): its header as the
// EXT-X-MAP, then one entry per fragment. The target duration is the
// longest fragment rounded up, so every EXTINF rounds to at most it.
// It is written here, never by ffmpeg. name must be a plain file name;
// frags must be what readFMP4 answers (at least one, each with a
// positive length and a positive, finite duration, none before the
// header).
func writePlaylist(w io.Writer, name string, initLen int64, frags []fragment) error {
	if !plainName(name) {
		return errors.New("playlist: the media name is not a plain file name")
	}
	if initLen <= 0 || len(frags) == 0 {
		return errors.New("playlist: no header or no fragment")
	}
	longest := 0.0
	for _, f := range frags {
		if f.Offset < initLen || f.Length <= 0 || !(f.DurationS > 0) || math.IsInf(f.DurationS, 0) {
			return errors.New("playlist: a fragment has no range or no duration")
		}
		longest = max(longest, f.DurationS)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n", int64(math.Ceil(longest)))
	b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	fmt.Fprintf(&b, "#EXT-X-MAP:URI=%q,BYTERANGE=\"%d@0\"\n", name, initLen)
	for _, f := range frags {
		fmt.Fprintf(&b, "#EXTINF:%.3f,\n#EXT-X-BYTERANGE:%d@%d\n%s\n", f.DurationS, f.Length, f.Offset, name)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	_, err := io.WriteString(w, b.String())
	return err
}

// plainName is a file name of letters, digits, '.', '_' and '-' only,
// not starting with '.': nothing a playlist line or URI could be
// broken by.
func plainName(s string) bool {
	if s == "" || s[0] == '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// packageOutput reads the encode's <scratch>/out/<mediaName> with
// readFMP4, writes its playlist as <scratch>/out/<playlistName> (a new
// file, 0600), and answers the converted duration: readFMP4's, but
// never more than the granted duration (spec A2, preflight F15: -t can
// let a last video frame or AAC frame, and the encoder's priming, run
// past it, and the console fails a result over the grant). It runs
// after every child is dead, so nothing can swap the file between its
// Lstat and its open. The media file must be a regular file, not a
// symlink, and is opened inside the output directory (Task 6's collect
// checks it again, by descriptor, before any upload).
//
// A file with no fragment (ffmpeg decoded nothing and still exited 0)
// is unreadable; anything else readFMP4 or the write refuses is
// engine_failed, with the reason logged.
func packageOutput(cfg Config, p media.Payload, mediaName, playlistName string) (durationMS int64, err error) {
	root, err := os.OpenRoot(filepath.Join(cfg.Scratch, "out"))
	if err != nil {
		return 0, packageFailed(cfg, "the output directory", err)
	}
	defer root.Close()
	lfi, err := root.Lstat(mediaName)
	if err != nil {
		return 0, packageFailed(cfg, mediaName, err)
	}
	if !lfi.Mode().IsRegular() {
		return 0, packageFailed(cfg, mediaName, errors.New("not a regular file"))
	}
	f, err := root.Open(mediaName)
	if err != nil {
		return 0, packageFailed(cfg, mediaName, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, packageFailed(cfg, mediaName, err)
	}
	initLen, frags, durationMS, err := readFMP4(f, fi.Size())
	if errors.Is(err, errNoFragments) {
		// engine.encode.empty (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg wrote no sample to %s", mediaName)
		return 0, jobError{media.CodeUnreadable}
	}
	if err != nil {
		return 0, packageFailed(cfg, mediaName, err)
	}
	out, err := root.OpenFile(playlistName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, packageFailed(cfg, playlistName, err)
	}
	err = writePlaylist(out, mediaName, initLen, frags)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, packageFailed(cfg, playlistName, err)
	}
	return min(durationMS, p.Limits.GrantedMS), nil
}

// packageFailed logs why an output could not be read or its playlist
// written and answers engine_failed. what is an output's name; err is
// the system's or readFMP4's, which quotes no byte of the file.
func packageFailed(cfg Config, what string, err error) error {
	// engine.encode.unusable (approved, Luna pass 5).
	cfg.Logf("codec: %s: %v", what, err)
	return jobError{media.CodeEngineFailed}
}
