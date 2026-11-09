package archive

import (
	"bytes"
	"errors"
	"testing"
)

// malformedZstd is a zstd frame whose sequence decoding panicked
// github.com/klauspost/compress before v1.20.2 (security review
// 2026-11-09, zstd-probe). It must now fail as an ordinary decode error.
func malformedZstd() []byte {
	b := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x38, 0x74, 0x06, 0x00, 0x42, 0xb8, 0x32, 0x0d, 0x1a, 0x00, 0x00, 0x00, 0x90, 0xaf, 0xfa, 0xff, 0x03, 0x00, 0x80, 0xff, 0x7f}
	b = append(b, bytes.Repeat([]byte{0xa5, 0x94, 0x52, 0x4a, 0x29}, 37)...)
	b = append(b, 0xa5, 0x94, 0x12, 0x00, 0xad, 0x56, 0x03, 0xee, 0xff, 0xdf, 0xb3, 0x1a, 0x1c, 0x1a, 0x00, 0xe0, 0xff, 0x1f, 0x0f, 0xb1, 0x9c, 0x5a, 0xcf, 0x4d, 0xe4, 0x1d, 0x7b, 0xab, 0x99, 0x5e, 0x01, 0x51, 0xa4, 0x73, 0xd8, 0xb1, 0xf3, 0x39, 0x4b, 0x67, 0xf6, 0xab, 0x1a, 0xab, 0x1a, 0xab, 0x1a)
	b = append(b, bytes.Repeat([]byte{0x8c, 0x31, 0xc6, 0x18, 0x63}, 1365)...)
	b = append(b, 0x8c, 0x31)
	b = append(b, bytes.Repeat([]byte{0x63, 0x8c, 0x31, 0xc6, 0x18}, 1365)...)
	b = append(b, 0x63, 0x2c)
	b = append(b, bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365)...)
	b = append(b, 0x31, 0x46)
	b = append(b, bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365)...)
	return append(b, 0x31, 0x06, 0x00)
}

// The malformed frame follows a valid frame holding a whole tar, so the
// decoder only meets it when Extract and Verify read the decoded stream on
// to its end (they do, to enforce decodedLimit); a frame in first position
// would be refused by the tar reader before its bad block was decoded.
func TestMalformedZstdFrameErrorsWithoutPanic(t *testing.T) {
	frame := append(tarZst(t, []rawEntry{reg("files/a", "x")}, nil), malformedZstd()...)

	t.Run("Extract", func(t *testing.T) {
		parent, files, env := extractTarget(t)
		if err := Extract(bytes.NewReader(frame), files, env); err == nil {
			t.Fatal("Extract accepted a malformed zstd frame")
		}
		assertUntouched(t, parent, files, env)
	})

	t.Run("Verify", func(t *testing.T) {
		pub, priv, b := keys(t)
		var sealed bytes.Buffer
		key, sealedSHA, err := Seal(bytes.NewReader(frame), pub, b, &sealed)
		if err != nil {
			t.Fatal(err)
		}
		m := Manifest{V: ManifestVersion, Plain: "sha256:x", Sealed: sealedSHA, Bytes: 1, Entries: []Entry{{Path: "files/a", Size: 1, SHA256: digestBytes([]byte("x"))}}, SealedDataKey: key, Chunk: ChunkSize}
		err = Verify(bytes.NewReader(sealed.Bytes()), m, priv, b)
		if err == nil {
			t.Fatal("Verify accepted a malformed zstd frame")
		}
		if errors.Is(err, ErrTooLarge) {
			t.Fatalf("Verify = %v, want a decode error", err)
		}
	})
}
