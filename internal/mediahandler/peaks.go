package mediahandler

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/carlosframework/platform/internal/media"
)

// audio-aac's waveform (spec §5.1): peaks.json holds peakCount values,
// each the peak absolute amplitude of the normalised mono mix in one of
// peakCount equal slices, scaled to 0..255.
const peakCount = 1000

// peaksRate is the sample rate of the mono mix the peaks are read from.
const peaksRate = "8000"

// peaksRaw is the mix's file, under <scratch>/tmp: raw 16-bit
// little-endian samples.
const peaksRaw = "peaks.raw"

// peaksArgs are the waveform's pass: the stream audioArgs encodes, with
// the same strip, grant and gain, mixed to mono at peaksRate, as raw
// 16-bit samples to <scratch>/tmp/peaks.raw (preflight F21).
func peaksArgs(cfg Config, f probeFacts, p media.Payload, demuxer string, gainDB float64) []string {
	args := ffmpegInputArgs(cfg, demuxer)
	args = append(args, "-map", "0:"+strconv.Itoa(f.AudioIndex), "-vn")
	args = append(args, stripArgs(p)...)
	return append(args,
		"-af", "aformat=channel_layouts=mono:sample_rates="+peaksRate+","+volumeFilter(gainDB),
		"-f", "s16le", "-c:a", "pcm_s16le", filepath.Join(cfg.Scratch, "tmp", peaksRaw))
}

// computePeaks reads samples 16-bit little-endian samples from r and
// answers the peaks: slice i covers samples [i·N/1000, (i+1)·N/1000),
// and its value is min(255, (max|s|·255 + 16383)/32767), the peak
// rounded to the nearest of 0..255 (-32768 is 255); an empty slice (N
// under 1,000) is 0. Fewer bytes than N samples, or a negative N, is
// an error; nothing past N samples is read. Slice i's end, (i+1)·N/1000,
// is computed only as i passes that many samples read, so it cannot
// overflow on any file that exists (8 h at peaksRate is 230,400,000).
func computePeaks(r io.Reader, samples int64) ([peakCount]uint8, error) {
	var out [peakCount]uint8
	if samples < 0 {
		return out, errors.New("negative sample count")
	}
	level := func(peak int64) uint8 { return uint8(min(255, (peak*255+16383)/32767)) }
	buf := make([]byte, 64<<10)
	slice, end := 0, samples/peakCount // slice 0 is [0, N/1000)
	var peak, i int64
	for i < samples {
		n := min(int64(len(buf)/2), samples-i)
		if _, err := io.ReadFull(r, buf[:2*n]); err != nil {
			return out, errors.New("fewer samples than the file's size")
		}
		for k := range n {
			s := int64(int16(binary.LittleEndian.Uint16(buf[2*k:])))
			for i >= end && slice < peakCount-1 {
				out[slice], peak = level(peak), 0
				slice++
				end = int64(slice+1) * samples / peakCount
			}
			peak = max(peak, s, -s)
			i++
		}
	}
	for ; slice < peakCount; slice++ {
		out[slice], peak = level(peak), 0
	}
	return out, nil
}

// writePeaks writes peaks.json exactly: {"version":1,"duration_ms":N,
// "peaks":[…]}, those keys in that order, no space, 1,000 integers.
// durationMS is the converted duration (the handler's, plan 3 Task 6);
// a negative one is an error.
func writePeaks(w io.Writer, durationMS int64, p [peakCount]uint8) error {
	if durationMS < 0 {
		return errors.New("negative duration")
	}
	b := make([]byte, 0, 64+4*peakCount)
	b = append(b, `{"version":1,"duration_ms":`...)
	b = strconv.AppendInt(b, durationMS, 10)
	b = append(b, `,"peaks":[`...)
	for i, v := range p {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendUint(b, uint64(v), 10)
	}
	b = append(b, "]}"...)
	_, err := w.Write(b)
	return err
}

// makePeaks runs the waveform's pass (peaksArgs, with the job's gain)
// and writes <scratch>/out/peaks.json for durationMS. Failures:
//
//   - the run failing: as encode maps it;
//   - a run that exited 0 and left no peaks.raw: unreadable (it decoded
//     nothing);
//   - peaks.raw not a regular file (the child and every descendant are
//     dead, so nothing changes it after the Lstat, but it may have left
//     a link, even one to a file inside the scratch), unreadable to the
//     handler, or shorter than its size says; peaks.json not writable
//     or already there: engine_failed.
//
// peaks.raw is removed before the run (ffmpeg, never given -y, would
// refuse to overwrite it) and after.
func makePeaks(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts, gainDB float64, durationMS int64) error {
	tmp, err := os.OpenRoot(filepath.Join(cfg.Scratch, "tmp"))
	if err != nil {
		return packageFailed(cfg, "the scratch tmp directory", err)
	}
	defer tmp.Close()
	if err := tmp.Remove(peaksRaw); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return packageFailed(cfg, peaksRaw, err)
	}
	if err := encode(ctx, cfg, "peaks", peaksArgs(cfg, f, p, demuxer, gainDB)); err != nil {
		return err
	}
	defer func() { _ = tmp.Remove(peaksRaw) }()
	lfi, err := tmp.Lstat(peaksRaw)
	if errors.Is(err, fs.ErrNotExist) {
		// engine.encode.empty (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg wrote no sample to %s", peaksRaw)
		return jobError{media.CodeUnreadable}
	}
	if err != nil {
		return packageFailed(cfg, peaksRaw, err)
	}
	if !lfi.Mode().IsRegular() {
		return packageFailed(cfg, peaksRaw, errors.New("not a regular file"))
	}
	raw, err := tmp.Open(peaksRaw)
	if err != nil {
		return packageFailed(cfg, peaksRaw, err)
	}
	defer raw.Close()
	peaks, err := computePeaks(raw, lfi.Size()/2)
	if err != nil {
		return packageFailed(cfg, peaksRaw, err)
	}
	out, err := os.OpenRoot(filepath.Join(cfg.Scratch, "out"))
	if err != nil {
		return packageFailed(cfg, "the output directory", err)
	}
	defer out.Close()
	w, err := out.OpenFile(audioNames[2], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return packageFailed(cfg, audioNames[2], err)
	}
	err = writePeaks(w, durationMS, peaks)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return packageFailed(cfg, audioNames[2], err)
	}
	return nil
}
