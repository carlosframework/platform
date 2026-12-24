package mediahandler

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

const (
	// progressEvery is the least time between two progress PUTs. Only a
	// percentage that has changed is sent, so one job makes at most 100.
	progressEvery = 3 * time.Second
	// progressTimeout bounds one progress PUT.
	progressTimeout = 5 * time.Second
	// progressFailures in a row end the reporting.
	progressFailures = 3
	// maxProgressLine is the longest line of ffmpeg's report that is read.
	maxProgressLine = 128
)

// progressArgs ask ffmpeg for its machine-readable report on stdout, which
// the encode otherwise leaves empty (it writes to a file).
var progressArgs = []string{"-progress", "pipe:1", "-stats_period", "2"}

// encodeReporting is encode for the video, writing how far it has got to
// the progress object (media.Progress) when the console granted one. It is
// best effort: the encode never waits for a PUT, no failure of one is the
// job's, and none is in flight once this returns.
func encodeReporting(ctx context.Context, cfg Config, p media.Payload, f probeFacts, args []string) error {
	total := min(f.DurationMS, p.Limits.GrantedMS)
	if cfg.Progress == "" || total <= 0 {
		return encode(ctx, cfg, "video", args)
	}
	m := newProgressMeter(total)
	stop := reportProgress(ctx, cfg, p, m.percent)
	defer stop()
	tail, err := runChildTo(ctx, cfg, cfg.FFmpeg, slices.Concat(progressArgs, args), filepath.Join(cfg.Scratch, "tmp"), m)
	return ffmpegOutcome(ctx, cfg, "video", err, tail, true)
}

// progressMeter reads ffmpeg's -progress report, lines of key=value, and
// offers the percentage on percent whenever it grows. Its Write never
// fails and never blocks, whatever ffmpeg prints: a percentage not yet
// taken is replaced by the newer one, and an over-long line is skipped.
type progressMeter struct {
	totalMS int64
	percent chan int // buffered: the latest, until it is taken
	last    int
	line    []byte
	long    bool
}

func newProgressMeter(totalMS int64) *progressMeter {
	return &progressMeter{totalMS: totalMS, percent: make(chan int, 1)}
}

func (m *progressMeter) Write(b []byte) (int, error) {
	for _, c := range b {
		switch {
		case c == '\n':
			if !m.long {
				m.read(string(m.line))
			}
			m.line, m.long = m.line[:0], false
		case len(m.line) == maxProgressLine:
			m.long = true
		default:
			m.line = append(m.line, c)
		}
	}
	return len(b), nil
}

// read takes one line. out_time_us is the output's time so far, "N/A"
// before the first packet.
func (m *progressMeter) read(line string) {
	v, ok := strings.CutPrefix(line, "out_time_us=")
	if !ok {
		return
	}
	us, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || us <= 0 {
		return
	}
	n := int(math.Min(99, float64(us)/float64(m.totalMS)/10)) // us of ms, as a percentage
	if n <= m.last {
		return
	}
	m.last = n
	select {
	case <-m.percent:
	default:
	}
	m.percent <- n // the only sender, on a channel just emptied
}

// reportProgress PUTs each percentage it is offered, progressEvery apart,
// until stop, which returns once nothing of it is left running.
func reportProgress(ctx context.Context, cfg Config, p media.Payload, percent <-chan int) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for failed := 0; failed < progressFailures; {
			select {
			case <-ctx.Done():
				return
			case n := <-percent:
				if putProgress(ctx, cfg, p, n) {
					failed = 0
				} else {
					failed++
				}
			}
			if cfg.wait(ctx, progressEvery) != nil {
				return
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// putProgress makes one attempt and reports whether the store took it. It
// logs nothing: no error of the client's may reach the log, since it
// quotes the URL (preflight F6).
func putProgress(ctx context.Context, cfg Config, p media.Payload, percent int) bool {
	if !cfg.Now().Before(time.Unix(p.Expiry, 0)) {
		return false
	}
	body, err := json.Marshal(media.Progress{Percent: percent})
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, progressTimeout)
	defer cancel()
	t := p.Transfers.ProgressTransfer(cfg.Progress)
	req, err := http.NewRequestWithContext(ctx, t.Method, p.Transfers.URL(t), bytes.NewReader(body))
	if err != nil {
		return false
	}
	for k, v := range t.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept-Encoding", "identity")
	client := *cfg.HTTP
	client.CheckRedirect = noRedirect
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
