package media

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ResultVersion is the result object's schema version.
const ResultVersion = 1

// SourceFacts are what the codec's probe found. HDR is set for an HDR
// video source (spec §11 A7: the console names its maximum from it).
type SourceFacts struct {
	DurationMS int64  `json:"duration_ms"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	VideoCodec string `json:"video_codec,omitempty"`
	AudioCodec string `json:"audio_codec,omitempty"`
	HDR        bool   `json:"hdr,omitempty"`
}

// OutputFact is one uploaded output.
type OutputFact struct {
	Name        string `json:"name"`
	Bytes       int64  `json:"bytes"`
	ETag        string `json:"etag"` // the MD5 of the bytes uploaded, lower-case hex: S3's single-part ETag, which HEAD must match
	ContentType string `json:"content_type"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

// Result is the result object the codec writes at ResultKey(execution). It
// is a message, not state: the job row is the authority (spec §5.4).
type Result struct {
	V         int          `json:"v"`
	Execution string       `json:"execution"`
	Error     string       `json:"error,omitempty"`
	Source    *SourceFacts `json:"source,omitempty"`
	FFmpeg    string       `json:"ffmpeg,omitempty"`
	Outputs   []OutputFact `json:"outputs,omitempty"`
}

// ParseResult decodes a result object strictly: at most MaxResultBytes,
// no unknown field and nothing after the object, version 1, the expected
// execution, and an error that is empty or a handler code. An error
// result carries the probe's source facts when the probe ran, held to the
// shapes below, and none when it did not. A success
// result must carry the source facts and exactly the preset's outputs,
// each once, each of 1 to MaxPutBytes bytes. Everything the console
// later answers is held to the shapes the handler writes (plan 3 Task 6
// fix 1), so a forged result cannot put free text in an API answer: the
// ffmpeg version ("" or up to 64 of letters, digits and ".+~:_-"); the
// source's codecs ("" or one the handler accepts); every dimension 0
// (absent) or 1 to MaxSide, a width and its height both or neither;
// each output's content type exactly ContentType(name); each output's
// ETag an MD5 in lower-case hex.
func ParseResult(b []byte, execution, preset string) (Result, error) {
	if len(b) > MaxResultBytes {
		return Result{}, fmt.Errorf("result is %d bytes, over %d", len(b), MaxResultBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r Result
	if err := dec.Decode(&r); err != nil {
		return Result{}, fmt.Errorf("result: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Result{}, errors.New("result: data after the object")
	}
	if r.V != ResultVersion {
		return Result{}, fmt.Errorf("result version %d, want %d", r.V, ResultVersion)
	}
	if r.Execution != execution {
		return Result{}, errors.New("result is for another execution")
	}
	if r.Error != "" {
		if !HandlerCodes[r.Error] {
			return Result{}, fmt.Errorf("result error %q is not a handler code", r.Error)
		}
		// The probe's facts, when it ran, are held to the success
		// result's shapes: the console names a maximum from them.
		if err := checkFacts(r); err != nil {
			return Result{}, err
		}
		return r, nil
	}
	if r.Source == nil {
		return Result{}, errors.New("result has no source facts")
	}
	names := OutputNames(preset)
	if names == nil {
		return Result{}, fmt.Errorf("preset %q is unknown", preset)
	}
	if len(r.Outputs) != len(names) {
		return Result{}, fmt.Errorf("result has %d outputs, want %d", len(r.Outputs), len(names))
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	for _, o := range r.Outputs {
		if !want[o.Name] {
			return Result{}, fmt.Errorf("result output %q is not expected or repeated", o.Name)
		}
		delete(want, o.Name)
		if o.Bytes < 1 || o.Bytes > MaxPutBytes {
			return Result{}, fmt.Errorf("result output %s is %d bytes", o.Name, o.Bytes)
		}
		if o.ContentType != ContentType(o.Name) {
			return Result{}, fmt.Errorf("result output %s has another content type", o.Name)
		}
		if !md5Hex(o.ETag) {
			return Result{}, fmt.Errorf("result output %s has an ETag that is not an MD5", o.Name)
		}
		if !dimensions(o.Width, o.Height) {
			return Result{}, fmt.Errorf("result output %s has dimensions out of bounds", o.Name)
		}
	}
	if err := checkFacts(r); err != nil {
		return Result{}, err
	}
	return r, nil
}

// resultVideoCodecs and resultAudioCodecs are the codec names the
// handler's check accepts (internal/mediahandler's videoCodecs and
// audioCodecs; its TestResultCodecsMatchTheChecks holds the two equal).
var (
	resultVideoCodecs = map[string]bool{"h264": true, "hevc": true, "vp8": true, "vp9": true, "av1": true}
	resultAudioCodecs = map[string]bool{"aac": true, "opus": true, "vorbis": true, "mp3": true, "flac": true,
		"pcm_u8": true, "pcm_s16le": true, "pcm_s16be": true, "pcm_s24le": true, "pcm_s24be": true,
		"pcm_s32le": true, "pcm_s32be": true, "pcm_f32le": true, "pcm_f32be": true, "pcm_f64le": true,
		"pcm_f64be": true, "pcm_alaw": true, "pcm_mulaw": true}
)

// checkFacts holds a result's version and source facts to the handler's
// shapes (see ParseResult). An error result has no source facts when the
// probe did not run.
func checkFacts(r Result) error {
	if !versionString(r.FFmpeg) {
		return errors.New("result ffmpeg version is not a version")
	}
	s := r.Source
	if s == nil {
		return nil
	}
	if s.VideoCodec != "" && !resultVideoCodecs[s.VideoCodec] {
		return errors.New("result source video codec is not one the handler accepts")
	}
	if s.AudioCodec != "" && !resultAudioCodecs[s.AudioCodec] {
		return errors.New("result source audio codec is not one the handler accepts")
	}
	if !dimensions(s.Width, s.Height) {
		return errors.New("result source dimensions out of bounds")
	}
	return nil
}

// dimensions reports whether w x h is absent (both 0) or both in 1 to
// MaxSide.
func dimensions(w, h int) bool {
	if w == 0 && h == 0 {
		return true
	}
	return w >= 1 && w <= MaxSide && h >= 1 && h <= MaxSide
}

// versionString reports whether v is "" or 1 to 64 of letters, digits
// and ".+~:_-" (what the handler reads from ffmpeg -version).
func versionString(v string) bool {
	if len(v) > 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(".+~:_-", c) >= 0) {
			return false
		}
	}
	return true
}

// md5Hex reports whether s is 32 lower-case hex characters.
func md5Hex(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
