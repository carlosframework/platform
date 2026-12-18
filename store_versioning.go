// store_versioning.go is `carlos store versioning`, `carlos store versions`
// and `carlos store restore` (store versioning spec,
// docs/superpowers/specs/2026-11-22-store-versioning-design.md §10.1). API
// mode only, like the rest of `store`: the console versions the bucket,
// lists its versions and copies one back with its own credentials, which
// is exactly what a store's own credential must never be able to do.
//
// The output is the copy deck's (docs/superpowers/notes/store-versioning-copy-deck.md),
// which has not been through copy review yet.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/objstore"
)

// storeVersioningCopy is this file's text by copy deck key. DRAFT, awaiting
// copy review: apply the review's edits here and in the deck together.
var storeVersioningCopy = map[string]string{
	"cli.versioning.usage": "usage: carlos store versioning <on|status> --app <a> [--environment <e>] [--keep-days <n>]",
	"cli.versioning.store_usage": "  versioning <on|status> --app <a> [--environment <e>] [--keep-days <n>]\n" +
		"                          keep old versions so you can undo deletes and\n" +
		"                          overwrites. Keep them for 30 days unless\n" +
		"                          --keep-days sets a longer period. Once on, it\n" +
		"                          stays on.\n" +
		"  versions --app <a> --key <key> [--after <id>] [--environment <e>]\n" +
		"                          list one object's versions, newest first.\n" +
		"  restore --app <a> --key <key> --version <id> [--environment <e>]\n" +
		"                          make an old version current again. Nothing is deleted.",
	"docs.cli.store_versioning":     "Keep old versions so you can undo deletes and overwrites. Keep them for 30 days unless --keep-days sets a longer period. Once on, it stays on.",
	"cli.versioning.flag_app":       "app whose store to use",
	"cli.versioning.flag_env":       "config environment whose store to use (default: the app's own)",
	"cli.versioning.flag_keep":      "days to keep old versions, from 30 to 365 (default: the store's current setting, or 30 if unset); can't be lowered",
	"cli.versioning.flag_key":       "the object's key (name)",
	"cli.versioning.flag_version":   "the version to make current again (from carlos store versions)",
	"cli.versioning.flag_after":     "list the versions older than this one (from the more line of the last page)",
	"cli.versioning.flag_create":    "keep old versions of this store's objects from the start (see carlos store versioning)",
	"cli.versioning.flag_create_kd": "days to keep old versions, from 30 to 365 (default 30); implies --versioning",
	"cli.versioning.bad_keep_days":  "--keep-days must be from 30 to 365",
	"cli.versioning.old_console":    "this console is older than store versioning, so this command stopped before provisioning. Ask your deployment operator to upgrade it, then run this command again",
	"cli.instances.old_console":     "this console is older than store versioning, so it did not turn on --store-versioning. Ask your operator to upgrade the console, then run this again",
	"cli.versioning.on":             "versioning  on",
	"cli.versioning.off":            "versioning  off",
	"cli.versioning.never":          "versioning  never turned on",
	"cli.versioning.keep":           "keep        old versions for %d days",
	"cli.versioning.bucket_ok":      "bucket      in place",
	"cli.versioning.bucket_pending": "bucket      set when the store is provisioned",
	"cli.versioning.bucket_stale":   "bucket      not set yet. Run the same command again",
	"cli.versioning.bucket_foreign": "bucket      changed: it has a lifecycle rule this platform didn't write",
	"cli.versioning.status_line_on": "  versioning: on, old versions kept %d days",
	"cli.versions.none":             "no versions of %s",
	"cli.versions.header":           "VERSION\tMODIFIED\tSIZE\tSTATE",
	"cli.versions.current":          "current",
	"cli.versions.old":              "old",
	"cli.versions.deleted":          "deleted",
	"cli.versions.more":             "more: run the same command with --after %s",
	"cli.restore.done":              "restored  %s\nfrom      %s\nnew       %s",
	"cli.versioning.unreadable":     "store versioning: can't read the response: %w",
	"cli.versioning.need_key":       "--key is required",
	"cli.versioning.need_version":   "--version is required",
}

func storeVersioningText(key string) string { return storeVersioningCopy[key] }

// apiVersioningReply mirrors the console's versioningAnswer.
type apiVersioningReply struct {
	Environment string `json:"environment"`
	Versioning  string `json:"versioning"`
	KeepDays    int    `json:"keep_days"`
	Bucket      string `json:"bucket"`
}

// apiObjectVersion mirrors objstore.ObjectVersion's wire shape.
type apiObjectVersion struct {
	VersionID    string    `json:"version_id"`
	Current      bool      `json:"current"`
	DeleteMarker bool      `json:"delete_marker"`
	Size         int64     `json:"size"`
	Modified     time.Time `json:"modified"`
}

type apiVersionsReply struct {
	Environment string             `json:"environment"`
	Key         string             `json:"key"`
	Versions    []apiObjectVersion `json:"versions"`
	Next        string             `json:"next"`
}

type apiRestoreReply struct {
	Environment  string `json:"environment"`
	Key          string `json:"key"`
	RestoredFrom string `json:"restored_from"`
	VersionID    string `json:"version_id"`
}

// apiStoreVersioningBlock mirrors objstore.Versioning in a store reply.
type apiStoreVersioningBlock struct {
	Enabled  bool `json:"enabled"`
	KeepDays int  `json:"keep_days"`
}

// instancesEnableBody is the instances enable door's body.
type instancesEnableBody struct {
	Channel         *string   `json:"channel,omitempty"`
	Seed            *[]string `json:"seed,omitempty"`
	PrivateStorage  *bool     `json:"private_storage,omitempty"`
	StoreVersioning *bool     `json:"store_versioning,omitempty"`
}

// storeVersioningCall is one JSON round trip to a versioning door, decoded
// into out. in nil is a GET.
func (s *apiSession) storeVersioningCall(ctx context.Context, path string, in, out any) error {
	var status int
	var body []byte
	var err error
	if in == nil {
		status, body, err = s.getJSON(ctx, path)
	} else {
		status, body, err = s.postJSON(ctx, path, in)
	}
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf(storeVersioningText("cli.versioning.unreadable"), err)
	}
	return nil
}

func (s *apiSession) storeVersioningSet(ctx context.Context, a apiAcct, app, env string, enabled bool, keepDays int) (apiVersioningReply, error) {
	in := struct {
		Enabled  bool `json:"enabled"`
		KeepDays int  `json:"keep_days,omitempty"`
	}{enabled, keepDays}
	var out apiVersioningReply
	err := s.storeVersioningCall(ctx, apiPath(a, app, storeEnvTail("/store/versioning", env)), in, &out)
	return out, err
}

func (s *apiSession) storeVersioningStatus(ctx context.Context, a apiAcct, app, env string) (apiVersioningReply, error) {
	var out apiVersioningReply
	err := s.storeVersioningCall(ctx, apiPath(a, app, storeEnvTail("/store/versioning", env)), nil, &out)
	return out, err
}

func (s *apiSession) storeVersions(ctx context.Context, a apiAcct, app, env, key, after string) (apiVersionsReply, error) {
	q := url.Values{"key": {key}}
	if after != "" {
		q.Set("after", after)
	}
	if env != "" {
		q.Set("environment", env)
	}
	var out apiVersionsReply
	err := s.storeVersioningCall(ctx, apiPath(a, app, "/store/versions?"+q.Encode()), nil, &out)
	return out, err
}

func (s *apiSession) storeRestore(ctx context.Context, a apiAcct, app, env, key, version string) (apiRestoreReply, error) {
	in := struct {
		Key       string `json:"key"`
		VersionID string `json:"version_id"`
	}{key, version}
	var out apiRestoreReply
	err := s.storeVersioningCall(ctx, apiPath(a, app, storeEnvTail("/store/restore", env)), in, &out)
	return out, err
}

// storeCreateVersioned is storeCreate for a store born versioned.
func (s *apiSession) storeCreateVersioned(ctx context.Context, a apiAcct, app, env, envPrefix string, keepDays int) (apiStoreReply, error) {
	return s.storeCreateVersionedIn(ctx, a, app, env, envPrefix, storePlace{}, keepDays)
}

// storeCreateVersionedIn is storeCreateVersioned for a store declared where
// place says (the zero storePlace for none).
func (s *apiSession) storeCreateVersionedIn(ctx context.Context, a apiAcct, app, env, envPrefix string, place storePlace, keepDays int) (apiStoreReply, error) {
	type versioning struct {
		KeepDays int `json:"keep_days,omitempty"`
	}
	in := struct {
		EnvPrefix  string     `json:"env_prefix,omitempty"`
		Region     string     `json:"region,omitempty"`
		Unscanned  bool       `json:"unscanned,omitempty"`
		Versioning versioning `json:"versioning"`
	}{envPrefix, place.Region, place.Unscanned, versioning{keepDays}}
	var out apiStoreReply
	err := s.storeVersioningCall(ctx, apiPath(a, app, storeEnvTail("/store", env)), in, &out)
	return out, err
}

// storeVersioningCommand is `carlos store versioning`: two raw leaves
// sharing runStoreVersioning. There is no off (store versioning spec
// decision 3): once on, a store stays versioned. Bare or any other word is
// its usage, exit 1.
func storeVersioningCommand() *clireg.Node {
	const cust = clireg.Customer
	leaf := func(verb string) *clireg.Node {
		return rawErr(verb, cust, func(args []string) error { return runStoreVersioning(args, verb) })
	}
	return &clireg.Node{
		Name:     "versioning",
		Audience: cust,
		Children: []*clireg.Node{leaf("on"), leaf("status")},
		OnError:  failedAsIs,
		FallbackErr: func(args, consumed []string) error {
			fmt.Fprintln(os.Stderr, storeVersioningText("cli.versioning.usage"))
			fmt.Fprintln(os.Stderr, "\n"+storeVersioningText("docs.cli.store_versioning"))
			return exitCode(1)
		},
	}
}

// storeVersionTarget is the flags every verb here shares, resolved to a
// session, account and app.
type storeVersionTarget struct {
	sess *apiSession
	acct apiAcct
	app  string
	env  string
}

// parseStoreVersionFlags parses args for verb with extra flags, then
// resolves the target.
//
// check, when set, runs right after the flags are parsed and before any
// session or default is resolved, so a bad flag is refused without
// contacting a console (Astra round 2 P2).
func parseStoreVersionFlags(verb string, args []string, extra func(*flag.FlagSet), check func(*flag.FlagSet) error) (storeVersionTarget, error) {
	fs := flag.NewFlagSet("store "+verb, flag.ExitOnError)
	app := appFlag(fs, storeVersioningText("cli.versioning.flag_app"))
	env := storeEnvironmentFlag(fs, storeVersioningText("cli.versioning.flag_env"))
	if extra != nil {
		extra(fs)
	}
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to act through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	if name != "" {
		if err := validAppName(name); err != nil {
			return storeVersionTarget{}, err
		}
	}
	if check != nil {
		if err := check(fs); err != nil {
			return storeVersionTarget{}, err
		}
	}
	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, storeVersioningText("cli.versioning.usage"))
	return storeVersionTarget{sess: sess, acct: acct, app: name, env: strings.TrimSpace(*env)}, nil
}

func runStoreVersioning(args []string, verb string) error {
	var keepDays *int
	t, err := parseStoreVersionFlags("versioning "+verb, args, func(fs *flag.FlagSet) {
		if verb == "on" {
			keepDays = fs.Int("keep-days", 0, storeVersioningText("cli.versioning.flag_keep"))
		}
	}, func(fs *flag.FlagSet) error {
		if keepDays != nil && flagWasSet(fs, "keep-days") {
			return keepDaysValid(*keepDays)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store versioning %s: %w", verb, err)
	}
	days := 0
	if keepDays != nil {
		days = *keepDays
	}
	if err := runStoreVersioningWith(context.Background(), t, verb, days, stdout); err != nil {
		return fmt.Errorf("store versioning %s: %w", verb, err)
	}
	return nil
}

// runStoreVersioningWith calls the door for verb and prints its answer.
func runStoreVersioningWith(ctx context.Context, t storeVersionTarget, verb string, keepDays int, w io.Writer) error {
	var res apiVersioningReply
	var err error
	switch verb {
	case "on":
		if keepDays != 0 {
			if err := keepDaysValid(keepDays); err != nil {
				return err
			}
		}
		res, err = t.sess.storeVersioningSet(ctx, t.acct, t.app, t.env, true, keepDays)
	case "status":
		res, err = t.sess.storeVersioningStatus(ctx, t.acct, t.app, t.env)
	default:
		return fmt.Errorf("unknown verb %q", verb)
	}
	if err != nil {
		return err
	}
	if t.env != "" && res.Environment != t.env {
		return storeEnvMismatch(apiStoreReply{Environment: res.Environment}, t.env)
	}
	printStoreVersioning(w, res)
	return nil
}

// printStoreVersioning is the deck's status block.
func printStoreVersioning(w io.Writer, res apiVersioningReply) {
	switch res.Versioning {
	case "on":
		fmt.Fprintln(w, storeVersioningText("cli.versioning.on"))
		fmt.Fprintf(w, storeVersioningText("cli.versioning.keep")+"\n", res.KeepDays)
	case "off":
		// Only a hand-edited record says off; no door writes one.
		fmt.Fprintln(w, storeVersioningText("cli.versioning.off"))
	default:
		fmt.Fprintln(w, storeVersioningText("cli.versioning.never"))
		return
	}
	switch res.Bucket {
	case "in_place":
		fmt.Fprintln(w, storeVersioningText("cli.versioning.bucket_ok"))
	case "pending":
		fmt.Fprintln(w, storeVersioningText("cli.versioning.bucket_pending"))
	case "rule_changed":
		warnf(w, "%s", strings.TrimPrefix(storeVersioningText("cli.versioning.bucket_foreign"), "bucket      "))
	default:
		warnf(w, "%s", strings.TrimPrefix(storeVersioningText("cli.versioning.bucket_stale"), "bucket      "))
	}
}

// printStoreVersioningLine is `carlos store status`'s one line, from the
// record alone. A store never versioned prints nothing.
func printStoreVersioningLine(w io.Writer, v *apiStoreVersioningBlock) {
	if v != nil && v.Enabled {
		fmt.Fprintf(w, storeVersioningText("cli.versioning.status_line_on")+"\n", v.KeepDays)
	}
}

func runStoreVersions(args []string) error {
	var key, after *string
	t, err := parseStoreVersionFlags("versions", args, func(fs *flag.FlagSet) {
		key = fs.String("key", "", storeVersioningText("cli.versioning.flag_key"))
		after = fs.String("after", "", storeVersioningText("cli.versioning.flag_after"))
	}, nil)
	if err != nil {
		return fmt.Errorf("store versions: %w", err)
	}
	if *key == "" {
		return errors.New("store versions: " + storeVersioningText("cli.versioning.need_key"))
	}
	res, err := t.sess.storeVersions(context.Background(), t.acct, t.app, t.env, *key, strings.TrimSpace(*after))
	if err != nil {
		return fmt.Errorf("store versions: %w", err)
	}
	printStoreVersions(stdout, res)
	return nil
}

// printStoreVersions is the deck's table, newest first as the door answers.
func printStoreVersions(w io.Writer, res apiVersionsReply) {
	if len(res.Versions) == 0 {
		fmt.Fprintf(w, storeVersioningText("cli.versions.none")+"\n", res.Key)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, storeVersioningText("cli.versions.header"))
	for _, v := range res.Versions {
		size, state := "-", storeVersioningText("cli.versions.deleted")
		if !v.DeleteMarker {
			n := v.Size
			size = humanBytes(&n)
			state = storeVersioningText("cli.versions.old")
			if v.Current {
				state = storeVersioningText("cli.versions.current")
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", v.VersionID, v.Modified.UTC().Format("2006-01-02 15:04 UTC"), size, state)
	}
	tw.Flush()
	if res.Next != "" {
		fmt.Fprintf(w, storeVersioningText("cli.versions.more")+"\n", shellQuote(res.Next))
	}
}

// keepDaysValid refuses a retention a person typed that is not 30 to 365.
func keepDaysValid(n int) error {
	if !objstore.ValidKeepDays(n) {
		return errors.New(storeVersioningText("cli.versioning.bad_keep_days"))
	}
	return nil
}

// storeCreateFlagsValid is `carlos store create`'s flag check before any
// session: the app name when one was given, and --keep-days when it was
// set at all (an explicit 0 is refused, not read as omitted).
func storeCreateFlagsValid(app string, keepDaysSet bool, keepDays int) error {
	if app != "" {
		if err := validAppName(app); err != nil {
			return err
		}
	}
	if keepDaysSet {
		return keepDaysValid(keepDays)
	}
	return nil
}

// shellQuote is s as one shell word: as is when it holds only characters no
// shell treats specially, else in single quotes with any single quote
// escaped, so a printed command can be pasted back safely.
func shellQuote(s string) string {
	safe := s != ""
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.=/:+,@%", c)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// storeVersioningEchoed checks that an instances enable asking for
// --store-versioning was answered by a console that set it (Astra round 1
// P1): an older console ignores the field and answers success.
func storeVersioningEchoed(asked *bool, m apiInstanceManifest) error {
	if asked != nil && *asked && !m.StoreVersioning {
		return errors.New(storeVersioningText("cli.instances.old_console"))
	}
	return nil
}

func runStoreRestore(args []string) error {
	var key, version *string
	t, err := parseStoreVersionFlags("restore", args, func(fs *flag.FlagSet) {
		key = fs.String("key", "", storeVersioningText("cli.versioning.flag_key"))
		version = fs.String("version", "", storeVersioningText("cli.versioning.flag_version"))
	}, nil)
	if err != nil {
		return fmt.Errorf("store restore: %w", err)
	}
	if *key == "" {
		return errors.New("store restore: " + storeVersioningText("cli.versioning.need_key"))
	}
	if strings.TrimSpace(*version) == "" {
		return errors.New("store restore: " + storeVersioningText("cli.versioning.need_version"))
	}
	res, err := t.sess.storeRestore(context.Background(), t.acct, t.app, t.env, *key, strings.TrimSpace(*version))
	if err != nil {
		return fmt.Errorf("store restore: %w", err)
	}
	fmt.Fprintf(stdout, storeVersioningText("cli.restore.done")+"\n", res.Key, res.RestoredFrom, res.VersionID)
	return nil
}
