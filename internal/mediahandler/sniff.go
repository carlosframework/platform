package mediahandler

import (
	"bytes"
	"errors"
	"io"
	"os"

	"github.com/carlosframework/platform/internal/media"
)

// sniffBytes is how much of the source sniff reads: enough for the
// longest magic it checks (RIFF....WAVE, 12 bytes).
const sniffBytes = 16

// sniff reads the source's first bytes in Go and answers the demuxer
// ffmpeg and ffprobe are forced to (spec §6; plan 3's Global
// Constraints). Both presets accept ISO BMFF (`ftyp` at offset 4: MP4,
// MOV, 3GP, M4A) as "mov" and EBML (Matroska, WebM) as "matroska";
// audio-aac also accepts MP3 (an ID3 tag, or an MPEG audio frame
// header) as "mp3", RIFF/WAVE as "wav", "fLaC" as "flac" and "OggS" as
// "ogg". Anything else, an unknown preset included, is
// unsupported_container, and no ffmpeg or ffprobe runs on it.
func sniff(head []byte, preset string) (demuxer string, err error) {
	if preset != media.PresetVideo720p && preset != media.PresetAudioAAC {
		return "", jobError{media.CodeUnsupportedContainer}
	}
	switch {
	case len(head) >= 8 && string(head[4:8]) == "ftyp":
		return "mov", nil
	case bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3}):
		return "matroska", nil
	}
	if preset != media.PresetAudioAAC {
		return "", jobError{media.CodeUnsupportedContainer}
	}
	switch {
	case bytes.HasPrefix(head, []byte("ID3")) || mpegAudioFrame(head):
		return "mp3", nil
	case len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WAVE":
		return "wav", nil
	case bytes.HasPrefix(head, []byte("fLaC")):
		return "flac", nil
	case bytes.HasPrefix(head, []byte("OggS")):
		return "ogg", nil
	}
	return "", jobError{media.CodeUnsupportedContainer}
}

// mpegAudioFrame reports whether head starts with an MPEG audio frame
// header: 11 sync bits, and none of the reserved values (version 01,
// layer 00, bitrate index 1111, sample rate index 11). Layer 00 is
// also how an AAC ADTS header starts, which is not MP3.
func mpegAudioFrame(head []byte) bool {
	if len(head) < 3 || head[0] != 0xff || head[1]&0xe0 != 0xe0 {
		return false
	}
	version, layer := (head[1]>>3)&3, (head[1]>>1)&3
	bitrate, rate := head[2]>>4, (head[2]>>2)&3
	return version != 1 && layer != 0 && bitrate != 15 && rate != 3
}

// readHead reads up to sniffBytes from the start of path; a shorter
// file answers what it has.
func readHead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, sniffBytes)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return head[:n], nil
}
