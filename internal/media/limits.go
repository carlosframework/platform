package media

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Limits are a deployment's media settings (CARLOS_MEDIA_LIMITS): the
// per-file maximums (spec §7.1), the per-account allowance used when there
// is no plan catalog (§7.3), and the fair-use figures (§7.2).
//
// VideoMax is 3 hours (spec §11 A9, Paul 2026-11-25), so a LiveKit Cloud
// recording, up to 3 hours a file, converts in one job: at the spike's
// 5.85 times real time for 1080p SDR on the long class, 3 hours fit the
// plan's 40-minute rule with a 40 GiB source, and at its slowest SDR run
// (5.42) they still end inside the 50-minute deadline.
// TestDefaultMaximumsFitTheLongClass holds the arithmetic.
//
// VideoMaxHDR is the maximum for an HDR video source up to 1080p, held to
// VideoMax (MaxHDR): the spike converted 1080p HDR at 2.71 times real
// time on the long class, against 5.85 for SDR, so two hours of it do not
// fit the class's 40-minute budget (spec §11 A7).
type Limits struct {
	VideoMax, VideoMaxHDR, VideoMaxHi, AudioMax time.Duration
	VideoBytes, AudioBytes                      int64
	AccountMinutes                              int64
	Short, Long                                 int
	AccountShort, AccountLong                   int
	AccountActive                               int
	PerMinute, Burst                            int
	Queue                                       int
}

// DefaultLimits is what ParseLimits("") gives.
func DefaultLimits() Limits {
	return Limits{
		VideoMax:       3 * time.Hour,
		VideoMaxHDR:    75 * time.Minute,
		VideoMaxHi:     30 * time.Minute,
		VideoBytes:     40 << 30,
		AudioMax:       8 * time.Hour,
		AudioBytes:     10 << 30,
		AccountMinutes: 0,
		Short:          6,
		Long:           2,
		AccountShort:   2,
		AccountLong:    1,
		AccountActive:  20,
		PerMinute:      30,
		Burst:          10,
		Queue:          200,
	}
}

// ParseLimits reads CARLOS_MEDIA_LIMITS: comma-separated key=value pairs
// over the defaults. Durations are in Go syntax (2h, 30m); byte sizes are
// an integer or <n>GiB / <n>MiB. An unknown or repeated key, a negative
// value, or a zero duration, size or count is an error; account_minutes
// may be 0 (no limit).
func ParseLimits(v string) (Limits, error) {
	l := DefaultLimits()
	if strings.TrimSpace(v) == "" {
		return l, nil
	}
	durations := map[string]*time.Duration{
		"video_max":     &l.VideoMax,
		"video_max_hdr": &l.VideoMaxHDR,
		"video_max_hi":  &l.VideoMaxHi,
		"audio_max":     &l.AudioMax,
	}
	sizes := map[string]*int64{
		"video_bytes": &l.VideoBytes,
		"audio_bytes": &l.AudioBytes,
	}
	counts := map[string]*int{
		"short":          &l.Short,
		"long":           &l.Long,
		"account_short":  &l.AccountShort,
		"account_long":   &l.AccountLong,
		"account_active": &l.AccountActive,
		"per_minute":     &l.PerMinute,
		"burst":          &l.Burst,
		"queue":          &l.Queue,
	}
	seen := map[string]bool{}
	for _, part := range strings.Split(v, ",") {
		key, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || key == "" || val == "" {
			return Limits{}, fmt.Errorf("media limits: %q is not key=value", part)
		}
		if seen[key] {
			return Limits{}, fmt.Errorf("media limits: %s is given twice", key)
		}
		seen[key] = true
		switch {
		case durations[key] != nil:
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 {
				return Limits{}, fmt.Errorf("media limits: %s=%s is not a positive duration", key, val)
			}
			*durations[key] = d
		case sizes[key] != nil:
			n, err := parseBytes(val)
			if err != nil {
				return Limits{}, fmt.Errorf("media limits: %s=%s: %v", key, val, err)
			}
			*sizes[key] = n
		case counts[key] != nil:
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 {
				return Limits{}, fmt.Errorf("media limits: %s=%s is not a positive count", key, val)
			}
			*counts[key] = n
		case key == "account_minutes":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return Limits{}, fmt.Errorf("media limits: account_minutes=%s is not a count of minutes", val)
			}
			l.AccountMinutes = n
		default:
			return Limits{}, fmt.Errorf("media limits: unknown key %s", key)
		}
	}
	return l, nil
}

// parseBytes reads an integer byte count or <n>GiB / <n>MiB, positive.
func parseBytes(v string) (int64, error) {
	mult := int64(1)
	switch {
	case strings.HasSuffix(v, "GiB"):
		mult, v = 1<<30, strings.TrimSuffix(v, "GiB")
	case strings.HasSuffix(v, "MiB"):
		mult, v = 1<<20, strings.TrimSuffix(v, "MiB")
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("not a positive size")
	}
	if n > (1<<62)/mult {
		return 0, fmt.Errorf("too large")
	}
	return n * mult, nil
}

// MaxBytes is the largest source the preset converts; 0 for an unknown
// preset.
func (l Limits) MaxBytes(preset string) int64 {
	switch preset {
	case PresetVideo720p:
		return l.VideoBytes
	case PresetAudioAAC:
		return l.AudioBytes
	}
	return 0
}

// MaxHDR is the maximum for an HDR video source up to 1080p: VideoMaxHDR,
// held to VideoMax.
func (l Limits) MaxHDR() time.Duration {
	return min(l.VideoMaxHDR, l.VideoMax)
}

// MaxDuration is the longest source the preset converts: for video,
// VideoMaxHi when the source is above 1080p (Above1080p), whatever its
// transfer; else MaxHDR for an HDR source; else VideoMax. For audio,
// AudioMax. It fills the deck's media.job.source_too_long and
// source_too_long_hdr.
func (l Limits) MaxDuration(preset string, width, height int, hdr bool) time.Duration {
	switch preset {
	case PresetVideo720p:
		if Above1080p(width, height) {
			return l.VideoMaxHi
		}
		if hdr {
			return l.MaxHDR()
		}
		return l.VideoMax
	case PresetAudioAAC:
		return l.AudioMax
	}
	return 0
}

// Granted is the class's granted duration: the class table's figure, or,
// where the table says "the preset maximum" (the long rows), VideoMax or
// AudioMax. 0 for an unknown class.
func (l Limits) Granted(k ClassKey) time.Duration {
	c, ok := classes[k]
	if !ok {
		return 0
	}
	if c.Granted != 0 {
		return c.Granted
	}
	switch k.Preset {
	case PresetVideo720p:
		return l.VideoMax
	case PresetAudioAAC:
		return l.AudioMax
	}
	return 0
}
