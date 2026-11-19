// media_cli.go is `carlos media convert`, `carlos media status` and `carlos
// system media status` (media conversion spec §5.2, §5.5). The verbs call
// the console's doors and print the copy deck's lines
// (docs/superpowers/notes/media-conversion-copy-deck.md, "CLI output").
// The root package never imports internal/media or internal/mediajobs, so
// the answers decode into the local structs below.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

// The deck's lines (cli.media.*, cli.system_media.*).
const (
	cliMediaID          = "id       %s"
	cliMediaState       = "state    %s"
	cliMediaStateFailed = "state    failed (%s)"
	cliMediaError       = "error    %s"
	cliMediaNext        = "next     carlos media status %s --app %s"
	cliMediaSource      = "source   %s, %s"
	cliMediaSourceAudio = "source   %s"
	cliMediaPrefix      = "prefix   %s"
	cliMediaOutput      = "output   %-10s  %-7s  %s"

	cliSysMediaEngine      = "engine   configured in %s"
	cliSysMediaEngineOff   = "engine   not configured"
	cliSysMediaImage       = "image    %s, built %s, ffmpeg %s"
	cliSysMediaImageNoDate = "image    %s, build date unknown, ffmpeg %s"
	cliSysMediaStale       = "warning  the image is %d days old. rebuild it and roll it out"
	cliSysMediaCheckOK     = "check    %-17s ok"
	cliSysMediaCheckRefuse = "check    %-17s refused (%s), so these jobs do not start"
	cliSysMediaCheckError  = "check    %-17s could not be read (%s), so these jobs wait"
	cliSysMediaQueued      = "queued   %d short, %d long"
	cliSysMediaRunning     = "running  %d short, %d long"
	cliSysMediaDone        = "done     %d in the last 24 hours"
	cliSysMediaFailed      = "failed   %d in the last 24 hours"
	cliSysMediaFailedBy    = "failed   %d in the last 24 hours: %s"
)

// The deck's help sentences, from docs.cli.media* and media.unknown_*.
const (
	docsCLIMedia           = "Convert an object from a terminal and follow the job. Apps call the same API with a Service token. See the Media conversion page."
	docsCLIMediaConvert    = "Starts converting one object, or shows the existing job when that object was already sent with the same preset and class. With --wait it follows the job until it is done or failed."
	docsCLIMediaStatus     = "Shows a conversion's state, its output files once it is done, and why it failed if it did."
	mediaPresetHelp        = "preset is video-720p or audio-aac"
	mediaClassHelp         = "class is short or long"
	mediaWaitHelp          = "follow the job until it is done or failed"
	mediaConsoleHelp       = "console origin to act through (default: the only logged-in one)"
	mediaSystemConsoleHelp = "console to act through (default: the only logged-in one)"
	mediaSystemUsage       = "usage: carlos system media status [--console <origin>]"
	mediaUsage             = "usage: carlos media <convert|status> --app <a> [flags]"

	mediaUsageConvert = "usage: carlos media convert <key> --app <a> [--preset <p>] [--class <c>] [--wait] [--account <sqid-or-name>] [--console <origin>]"
	mediaUsageStatus  = "usage: carlos media status <id> --app <a> [--account <sqid-or-name>] [--console <origin>]"
)

// errMediaJobFailed is what --wait returns for a job that ended failed. The
// job's lines are printed already, so the caller exits 1 and says no more.
var errMediaJobFailed = errors.New("media job failed")

// mediaPollErrors is how many polls in a row may fail before --wait gives
// up; the next one is returned.
const mediaPollErrors = 3

// mediaPollEvery is how often --wait asks again.
var mediaPollEvery = 3 * time.Second

// ---- carlos media ------------------------------------------------------

// mediaCommand is `carlos media`. Bare or any other word is the usage on
// stderr, exit 1. Its verbs return their errors to main (failedAsIs).
func mediaCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "media",
		Audience: cust,
		Children: []*clireg.Node{rawErr("convert", cust, runMediaConvert), rawErr("status", cust, runMediaStatus)},
		OnError:  failedAsIs,
		FallbackErr: func(args, consumed []string) error {
			fmt.Fprintf(os.Stderr, mediaUsage+"\n\n%s\n\n%s\n", docsCLIMedia, mediaUsageConvert+"\n"+mediaUsageStatus)
			return exitCode(1)
		},
	}
}

func runMediaConvert(args []string) error {
	fs := flag.NewFlagSet("media convert", flag.ExitOnError)
	app := appFlag(fs, "")
	preset := fs.String("preset", "", mediaPresetHelp)
	class := fs.String("class", "", mediaClassHelp)
	wait := fs.Bool("wait", false, mediaWaitHelp)
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, mediaConsoleHelp)
	fs.Usage = flagUsage(fs, mediaUsageConvert+"\n\n"+docsCLIMediaConvert)
	pos, _ := parseInterspersed(fs, args)
	if len(pos) != 1 {
		fs.Usage()
		return exitCode(2)
	}
	sess, acct, name, err := mediaSession(*consoleFlag, acctRaw, acctIDRaw, *app, mediaUsageConvert)
	if err != nil {
		return err
	}
	body := map[string]string{"key": pos[0]}
	if *preset != "" {
		body["preset"] = *preset
	}
	if *class != "" {
		body["class"] = *class
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = runMediaConvertWith(ctx, sess, acct, name, body, *wait, stdout)
	stop()
	if errors.Is(err, errMediaJobFailed) {
		// The job's failed state and error are printed already: exit 1
		// with no second message.
		return exitCode(1)
	}
	return err
}

func runMediaStatus(args []string) error {
	fs := flag.NewFlagSet("media status", flag.ExitOnError)
	app := appFlag(fs, "")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, mediaConsoleHelp)
	fs.Usage = flagUsage(fs, mediaUsageStatus+"\n\n"+docsCLIMediaStatus)
	pos, _ := parseInterspersed(fs, args)
	if len(pos) != 1 {
		fs.Usage()
		return exitCode(2)
	}
	sess, acct, name, err := mediaSession(*consoleFlag, acctRaw, acctIDRaw, *app, mediaUsageStatus)
	if err != nil {
		return err
	}
	return runMediaStatusWith(context.Background(), sess, acct, name, pos[0], stdout)
}

func mediaSession(consoleFlag string, acctRaw, acctIDRaw *string, app, usage string) (*apiSession, apiAcct, string, error) {
	app = strings.TrimSpace(app)
	if app != "" {
		if err := validAppName(app); err != nil {
			return nil, apiAcct{}, "", fmt.Errorf("media: %w", err)
		}
	}
	sess := requireStoreAPISession(consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	return sess, acct, resolvedApp(sess, acct, app, usage), nil
}

// runMediaConvertWith submits the conversion and prints the job; with wait
// it asks every mediaPollEvery until the job is done or failed, printing a
// state line each time the state changes.
func runMediaConvertWith(ctx context.Context, s *apiSession, acct apiAcct, app string, body map[string]string, wait bool, w io.Writer) error {
	job, _, err := s.mediaConvert(ctx, acct, app, body)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, cliMediaID+"\n", job.ID)
	printMediaState(w, job)
	failures := 0
	for wait && !job.settled() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(mediaPollEvery):
		}
		next, _, err := s.mediaJob(ctx, acct, app, job.ID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if failures++; failures > mediaPollErrors {
				return err
			}
			continue
		}
		failures = 0
		if next.State != job.State {
			printMediaState(w, next)
		}
		job = next
	}
	printMediaRest(w, job, app)
	if wait && job.State == "failed" {
		return errMediaJobFailed
	}
	return nil
}

// runMediaStatusWith reads one job and prints it whole.
func runMediaStatusWith(ctx context.Context, s *apiSession, acct apiAcct, app, id string, w io.Writer) error {
	job, _, err := s.mediaJob(ctx, acct, app, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, cliMediaID+"\n", job.ID)
	printMediaState(w, job)
	printMediaRest(w, job, app)
	return nil
}

// printMediaState is the state line, with a failed job's code.
func printMediaState(w io.Writer, j mediaJobAnswer) {
	if j.State == "failed" && j.Error != nil {
		fmt.Fprintf(w, cliMediaStateFailed+"\n", j.Error.Code)
		return
	}
	fmt.Fprintf(w, cliMediaState+"\n", j.State)
}

// printMediaRest is everything after the id and state lines: the failed
// job's error, the done job's source and outputs, or the next command for
// a job not settled.
func printMediaRest(w io.Writer, j mediaJobAnswer, app string) {
	switch j.State {
	case "failed":
		if j.Error != nil {
			printMediaWrapped(w, cliMediaError, j.Error.Message)
		}
	case "done":
		if j.Source != nil {
			d := (time.Duration(j.Source.DurationMS) * time.Millisecond).Round(time.Second)
			if j.Source.Width > 0 && j.Source.Height > 0 {
				fmt.Fprintf(w, cliMediaSource+"\n", d, fmt.Sprintf("%dx%d", j.Source.Width, j.Source.Height))
			} else {
				fmt.Fprintf(w, cliMediaSourceAudio+"\n", d)
			}
		}
		if len(j.Outputs) == 0 {
			return
		}
		prefix := ""
		if i := strings.LastIndex(j.Outputs[0].Key, "/"); i >= 0 {
			prefix = j.Outputs[0].Key[:i+1]
		}
		fmt.Fprintf(w, cliMediaPrefix+"\n", prefix)
		for _, o := range j.Outputs {
			size := o.Bytes
			dims := ""
			if o.Width > 0 && o.Height > 0 {
				dims = fmt.Sprintf("%dx%d", o.Width, o.Height)
			}
			fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf(cliMediaOutput, strings.TrimPrefix(o.Key, prefix), humanBytes(&size), dims), " "))
		}
	default:
		fmt.Fprintf(w, cliMediaNext+"\n", j.ID, app)
	}
}

// printMediaWrapped prints format filled with text, wrapped at 80 columns
// with continuation lines under the nine-column indent.
func printMediaWrapped(w io.Writer, format, text string) {
	line := fmt.Sprintf(format, "")
	indent := strings.Repeat(" ", len(line))
	line = strings.TrimRight(line, " ")
	first := true
	for _, word := range strings.Fields(text) {
		switch {
		case first:
			line += strings.Repeat(" ", len(indent)-len(line)) + word
			first = false
		case len(line)+1+len(word) > 80:
			fmt.Fprintln(w, line)
			line = indent + word
		default:
			line += " " + word
		}
	}
	fmt.Fprintln(w, line)
}

// ---- carlos system media -----------------------------------------------

// systemMediaCommand is `carlos system media status`, shaped like
// systemPDFCommand.
func systemMediaCommand() *clireg.Node {
	return &clireg.Node{
		Name:     "media",
		Audience: clireg.Operator,
		Children: []*clireg.Node{rawErr("status", clireg.Operator, runSystemMediaStatus)},
		OnError:  failedAsIs,
		FallbackErr: func(args, _ []string) error {
			systemUsage()
			if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
				return nil
			}
			return exitCode(2)
		},
	}
}

func runSystemMediaStatus(args []string) error {
	fs := flag.NewFlagSet("system media status", flag.ExitOnError)
	consoleFlag := consoleOption(fs, mediaSystemConsoleHelp)
	fs.Usage = flagUsage(fs, mediaSystemUsage)
	fs.Parse(args)
	if fs.NArg() != 0 {
		fs.Usage()
		return exitCode(2)
	}
	sess := requireStoreAPISession(*consoleFlag)
	st, err := sess.systemMediaStatus(context.Background())
	if err != nil {
		return err
	}
	printSystemMedia(stdout, st)
	return nil
}

// mediaCheckOrder is the classes in the order the deck prints them.
var mediaCheckOrder = []string{"video-720p/short", "video-720p/long", "audio-aac/short", "audio-aac/long"}

func printSystemMedia(w io.Writer, st mediaSystemStatus) {
	if !st.Configured {
		fmt.Fprintln(w, cliSysMediaEngineOff)
		return
	}
	fmt.Fprintf(w, cliSysMediaEngine+"\n", st.Region)
	digest := st.Image.Digest
	if len(digest) > 19 {
		digest = digest[:19]
	}
	if t, err := time.Parse(time.RFC3339, st.Image.BuiltAt); err == nil {
		fmt.Fprintf(w, cliSysMediaImage+"\n", digest, t.UTC().Format("2006-01-02"), st.Image.FFmpeg)
	} else {
		fmt.Fprintf(w, cliSysMediaImageNoDate+"\n", digest, st.Image.FFmpeg)
	}
	if st.Image.AgeDays != nil && *st.Image.AgeDays > 30 {
		fmt.Fprintf(w, cliSysMediaStale+"\n", *st.Image.AgeDays)
	}
	// The image check first when it could not be read, then the classes in
	// the deck's order, then any check this binary does not know, sorted.
	seen := map[string]bool{}
	var names []string
	if _, ok := st.Checks["image"]; ok {
		names = append(names, "image")
		seen["image"] = true
	}
	for _, n := range mediaCheckOrder {
		if _, ok := st.Checks[n]; ok {
			names = append(names, n)
			seen[n] = true
		}
	}
	var extra []string
	for n := range st.Checks {
		if !seen[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	for _, n := range append(names, extra...) {
		v := st.Checks[n]
		switch {
		case v == "ok":
			fmt.Fprintf(w, cliSysMediaCheckOK+"\n", n)
		case strings.HasPrefix(v, "refused: "):
			fmt.Fprintf(w, cliSysMediaCheckRefuse+"\n", n, cleanControl(strings.TrimPrefix(v, "refused: ")))
		case strings.HasPrefix(v, "error: "):
			fmt.Fprintf(w, cliSysMediaCheckError+"\n", n, cleanControl(strings.TrimPrefix(v, "error: ")))
		default:
			fmt.Fprintf(w, cliSysMediaCheckError+"\n", n, cleanControl(v))
		}
	}
	fmt.Fprintf(w, cliSysMediaQueued+"\n", st.Queued["short"], st.Queued["long"])
	fmt.Fprintf(w, cliSysMediaRunning+"\n", st.Running["short"], st.Running["long"])
	fmt.Fprintf(w, cliSysMediaDone+"\n", st.Done24h)
	if len(st.FailedBy24) == 0 {
		fmt.Fprintf(w, cliSysMediaFailed+"\n", st.Failed24h)
		return
	}
	codes := make([]string, 0, len(st.FailedBy24))
	for c := range st.FailedBy24 {
		codes = append(codes, c)
	}
	sort.Slice(codes, func(i, j int) bool {
		if st.FailedBy24[codes[i]] != st.FailedBy24[codes[j]] {
			return st.FailedBy24[codes[i]] > st.FailedBy24[codes[j]]
		}
		return codes[i] < codes[j]
	})
	parts := make([]string, len(codes))
	for i, c := range codes {
		parts[i] = fmt.Sprintf("%s %d", cleanControl(c), st.FailedBy24[c])
	}
	fmt.Fprintf(w, cliSysMediaFailedBy+"\n", st.Failed24h, strings.Join(parts, ", "))
}

// cleanControl drops control characters from text the console sent.
func cleanControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
