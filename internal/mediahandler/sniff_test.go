package mediahandler

import (
	"bytes"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// Heads for each family, as the first bytes of a real file would be.
var (
	headMP4  = []byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2avc1mp41")
	headMOV  = []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ")
	headM4A  = []byte("\x00\x00\x00\x1cftypM4A \x00\x00\x00\x00M4A mp42isom")
	headMKV  = []byte("\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01\x42\xf7\x81\x01\x42\xf2\x81\x04webm")
	headID3  = []byte("ID3\x04\x00\x00\x00\x00\x0f\x76TIT2")
	headMPEG = []byte("\xff\xfb\x90\x64\x00\x00\x00\x00") // MPEG-1 layer III, 128 kbit/s, 44.1 kHz
	headWAV  = []byte("RIFF\x24\x08\x00\x00WAVEfmt \x10\x00\x00\x00")
	headFLAC = []byte("fLaC\x00\x00\x00\x22\x12\x00\x12\x00")
	headOGG  = []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00")
)

// TestSniffTable: each family under each preset, and what is refused.
// Spec §6 and plan 3's Global Constraints: ISO BMFF and Matroska for
// both presets, MP3, WAV, FLAC and Ogg for audio-aac only; anything
// else is unsupported_container. An MP3 under video-720p is refused
// here, before ffprobe runs (preflight F17).
func TestSniffTable(t *testing.T) {
	const (
		video = media.PresetVideo720p
		audio = media.PresetAudioAAC
		none  = ""
	)
	cases := []struct {
		name         string
		head         []byte
		video, audio string // the demuxer, or none for unsupported_container
	}{
		{"mp4", headMP4, "mov", "mov"},
		{"mov", headMOV, "mov", "mov"},
		{"m4a", headM4A, "mov", "mov"},
		{"matroska/webm", headMKV, "matroska", "matroska"},
		{"mp3 with ID3", headID3, none, "mp3"},
		{"mp3 frame sync", headMPEG, none, "mp3"},
		{"mpeg-2 layer iii frame", []byte("\xff\xf3\x64\xc4"), none, "mp3"},
		{"wav", headWAV, none, "wav"},
		{"flac", headFLAC, none, "flac"},
		{"ogg", headOGG, none, "ogg"},
		{"hls playlist", []byte("#EXTM3U\n#EXT-X-VERSION:7\n"), none, none},
		{"xml", []byte("<?xml version=\"1.0\"?><MPD"), none, none},
		{"pdf", []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n"), none, none},
		{"empty", nil, none, none},
		{"seven bytes of an mp4", headMP4[:7], none, none},
		{"ftyp at offset 0", []byte("ftypisom\x00\x00\x02\x00"), none, none},
		{"riff not wave", []byte("RIFF\x24\x08\x00\x00AVI LIST"), none, none},
		{"riff too short", []byte("RIFF\x24\x08\x00\x00WAV"), none, none},
		{"aac adts (layer 00)", []byte("\xff\xf1\x50\x80\x02\x1f\xfc"), none, none},
		{"mpeg reserved version", []byte("\xff\xeb\x90\x64"), none, none},
		{"mpeg bad bitrate", []byte("\xff\xfb\xf0\x64"), none, none},
		{"mpeg bad sample rate", []byte("\xff\xfb\x9c\x64"), none, none},
		{"two bytes of sync", []byte("\xff\xfb"), none, none},
		{"png", []byte("\x89PNG\r\n\x1a\n"), none, none},
		{"html", []byte("<!doctype html><html>"), none, none},
	}
	for _, c := range cases {
		for _, pc := range []struct{ preset, want string }{{video, c.video}, {audio, c.audio}} {
			got, err := sniff(c.head, pc.preset)
			if pc.want == none {
				if codeOf(err) != media.CodeUnsupportedContainer || got != "" {
					t.Errorf("%s under %s: sniff = %q, %s; want unsupported_container", c.name, pc.preset, got, codeOf(err))
				}
				continue
			}
			if err != nil || got != pc.want {
				t.Errorf("%s under %s: sniff = %q, %s; want %q", c.name, pc.preset, got, codeOf(err), pc.want)
			}
		}
	}
	// An unknown preset accepts nothing, not even an MP4.
	if got, err := sniff(headMP4, "video-4k"); codeOf(err) != media.CodeUnsupportedContainer || got != "" {
		t.Errorf("unknown preset: sniff = %q, %s", got, codeOf(err))
	}
}

// magicPresent reports whether head carries the magic of the family
// the demuxer stands for: the property FuzzSniff holds sniff to,
// written separately from sniff.
func magicPresent(head []byte, demuxer string) bool {
	switch demuxer {
	case "mov":
		return len(head) >= 8 && string(head[4:8]) == "ftyp"
	case "matroska":
		return bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3})
	case "mp3":
		if bytes.HasPrefix(head, []byte("ID3")) {
			return true
		}
		return len(head) >= 3 && head[0] == 0xff && head[1]&0xe0 == 0xe0 &&
			(head[1]>>3)&3 != 1 && (head[1]>>1)&3 != 0 && head[2]>>4 != 15 && (head[2]>>2)&3 != 3
	case "wav":
		return len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WAVE"
	case "flac":
		return bytes.HasPrefix(head, []byte("fLaC"))
	case "ogg":
		return bytes.HasPrefix(head, []byte("OggS"))
	}
	return false
}

// FuzzSniff: sniff never panics, answers a demuxer or
// unsupported_container and nothing else, never answers a family whose
// magic is absent, and answers an audio-only family only for audio-aac.
func FuzzSniff(f *testing.F) {
	for _, h := range [][]byte{headMP4, headMOV, headM4A, headMKV, headID3, headMPEG, headWAV, headFLAC, headOGG, nil, []byte("#EXTM3U"), []byte("%PDF-1.7")} {
		f.Add(h, true)
		f.Add(h, false)
	}
	f.Fuzz(func(t *testing.T, head []byte, video bool) {
		preset := media.PresetAudioAAC
		if video {
			preset = media.PresetVideo720p
		}
		got, err := sniff(head, preset)
		if err != nil {
			if got != "" || codeOf(err) != media.CodeUnsupportedContainer {
				t.Fatalf("sniff = %q, %v", got, err)
			}
			return
		}
		if !magicPresent(head, got) {
			t.Fatalf("sniff answered %q for % x, whose magic is absent", got, head)
		}
		if video && got != "mov" && got != "matroska" {
			t.Fatalf("sniff answered %q under video-720p", got)
		}
	})
}
