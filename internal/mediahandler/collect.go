package mediahandler

import (
	"errors"
	"os"
	"syscall"

	"github.com/carlosframework/platform/internal/media"
)

// The output bounds (spec §5.1, plan 3's Global Constraints): the media
// file is at most the job's output limit and never more than one PUT
// carries (outputBounds); the rest have fixed bounds.
const (
	playlistBound = 4 << 20
	posterBound   = 16 << 20
	peaksBound    = 64 << 10
)

// collected is one output, opened by collect: its name, the open file
// every byte of its upload is read from, and its size at the open.
type collected struct {
	Name string
	File *os.File
	Size int64
}

// outputBounds are each output's size bound for p: video.mp4 and
// audio.mp4 at most min(p's output limit, media.MaxPutBytes) (a limit of
// 0 or less is media.MaxPutBytes: preflight F37), the playlists 4 MiB,
// the poster 16 MiB, peaks.json 64 KiB.
func outputBounds(p media.Payload) map[string]int64 {
	big := int64(media.MaxPutBytes)
	if p.Limits.OutputBytes > 0 {
		big = min(big, p.Limits.OutputBytes)
	}
	return map[string]int64{
		"video.mp4": big, "audio.mp4": big,
		"video.m3u8": playlistBound, "audio.m3u8": playlistBound,
		"poster.jpg": posterBound,
		"peaks.json": peaksBound,
	}
}

// mediaOutput reports whether name is a preset's media file, the one
// output a source can make too large (output_too_large); any other
// output over its bound is the engine's failure.
func mediaOutput(name string) bool { return name == "video.mp4" || name == "audio.mp4" }

// outputRefused is collect's refusal of one output: the output's name
// (or "the output directory"), a fixed reason, and the job error it
// is (engine_failed, or output_too_large for an oversized media file).
// Its text holds only those and the system's error number: no path
// outside the scratch, nothing of the file.
type outputRefused struct{ name, why, code string }

func (e outputRefused) Error() string { return "output " + e.name + " refused: " + e.why }

func (e outputRefused) Unwrap() error { return jobError{e.code} }

// closeCollected closes every file of cs.
func closeCollected(cs []collected) {
	for _, c := range cs {
		if c.File != nil {
			_ = c.File.Close()
		}
	}
}

// The scratch is full when what its user may still write is under
// scratchFullBytes, or its free inodes under scratchFullInodes (spec
// §5.5: the task's ephemeral storage bounds a job's bytes and files).
// A writer meets ENOSPC with a few blocks left at most, so a margin of
// 16 MiB holds whatever block size and delayed allocation leave over.
const (
	scratchFullBytes  = 16 << 20
	scratchFullInodes = 64
)

// diskIsFull is scratchFull's rule over statfs's numbers: available
// blocks of bsize bytes, and total and free inodes (a file system that
// reports no inodes, files 0, has no inode limit).
func diskIsFull(bavail, bsize, files, ffree uint64) bool {
	if bsize > 0 && bavail < (scratchFullBytes+bsize-1)/bsize {
		return true
	}
	return files > 0 && ffree < scratchFullInodes
}

// sysReason is err's system error text alone (a *PathError's path,
// which is under the scratch, is dropped), or a fixed text.
func sysReason(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return "an error"
}
