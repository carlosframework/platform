// The `carlos images` verb family (edge image resize plan 1, Task 14): the
// key an app signs image URLs with, and a resized image's URL for testing.
// An app signs its own URLs in its own code.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/imageurl"
)

const imagesUsage = `usage: carlos images <key|rotate-key|url> [flags]

  key        --app <a> [--delete] [flags]
                  create the key the app signs image URLs with, or finish a
                  key change that stopped part way. --delete removes the keys
  rotate-key --app <a> [flags]
                  make a new key. URLs signed with the previous key keep
                  working until the next rotation
  url        --app <a> --w <px> [--h <px>] [--fit cover] [--q <n>] [--f <format>] <path>
                  print the URL of a resized image, signed when
                  CARLOS_IMAGE_KEY is set

  --account    <a>       account (sqid or name; default: your only account)
  --account-id <id>      account sqid, matched as a sqid ONLY
  --console    <origin>  console to act through (default: the only logged-in one)

key and rotate-key need you to be signed in (carlos auth login).
`

// imagesCommand is `carlos images`: key, rotate-key and url.
func imagesCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "images",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("key", cust, func(args []string) error { return runImagesKey("key", args) }),
			rawErr("rotate-key", cust, func(args []string) error { return runImagesKey("rotate-key", args) }),
			rawErr("url", cust, runImagesURL),
		},
		FallbackErr: func(args, consumed []string) error { return imagesUsageError() },
	}
}

func imagesUsageError() error { return &exitError{code: 2, err: errors.New(imagesUsage)} }

// runImagesKey is `carlos images key` and `carlos images rotate-key`.
func runImagesKey(verb string, args []string) error {
	fs := flag.NewFlagSet("images "+verb, flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app that signs its image URLs with the key")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, supersedes -account")
	change, del := imagesRotate, false
	if verb == "key" {
		change = imagesEnsure
		fs.BoolVar(&del, "delete", false, "remove the app's image keys, so its signed URLs stop working")
	}
	fs.Parse(args)
	if fs.NArg() > 0 {
		return imagesUsageError()
	}
	if del {
		change = imagesDelete
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New("carlos images works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). unset it and run carlos auth login -console <url>.")
	}
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name := resolvedApp(sess, acct, *app, imagesUsage)
	message, err := resolveMutationMessage(fs, messageFlags)
	if err != nil {
		return err
	}
	var res apiImagesResult
	if change == imagesRotate {
		res, err = sess.imagesRotateKey(context.Background(), acct, name, message)
	} else {
		res, err = sess.imagesKey(context.Background(), acct, name, del, message)
	}
	if err != nil {
		return err
	}
	if !printImagesChange(stdout, name, change, res) {
		return exitCode(1)
	}
	return nil
}

// runImagesURL prints the URL alone on stdout, so a script can take it; what
// it has to say about it goes to stderr.
func runImagesURL(args []string) error {
	fs := flag.NewFlagSet("images url", flag.ExitOnError)
	app := appFlag(fs, "app that serves the image")
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, supersedes -account")
	var f imageURLFlags
	fs.StringVar(&f.W, "w", "", "width in pixels, 1 to 4096")
	fs.StringVar(&f.H, "h", "", "height in pixels, 1 to 4096")
	fs.StringVar(&f.Fit, "fit", "", "cover fills the box and crops the rest. inside, the default, fits the whole image in the box")
	fs.StringVar(&f.Q, "q", "", "quality, 1 to 100. needs a signed URL")
	fs.StringVar(&f.F, "f", "", "avif, webp, jpeg or png, instead of the best format the visitor's browser accepts. needs a signed URL")
	words, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(words) != 1 {
		return imagesUsageError()
	}
	o, err := f.options()
	if err != nil {
		return err
	}
	u, signed, err := imageURL(o, words[0], strings.TrimSpace(os.Getenv("CARLOS_IMAGE_KEY")))
	if err != nil {
		return err
	}
	acct, err := apiAccountErr(acctRaw, acctIDRaw)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, u)
	if signed {
		return nil
	}
	// The URL stands whatever the console says, so a check that cannot be
	// made is reported and does not fail the command.
	name, refused, err := checkUnsigned(o, *consoleFlag, acct, *app)
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, "carlos images url:", err)
	case refused:
		printImageUnsigned(os.Stderr, name)
	}
	return nil
}

// checkUnsigned asks the console whether the app's servers will refuse o
// unsigned. In direct bucket mode there is no console to ask. What finding
// the app has to say goes to stderr, and it never asks a question: the URL is
// already out.
func checkUnsigned(o imageurl.Options, console string, acct apiAcct, app string) (name string, refused bool, err error) {
	orig := stdout
	stdout = os.Stderr
	defer func() { stdout = orig }()
	ctx := context.Background()
	sess, err := resolveMode(console)
	if err != nil || sess == nil {
		return "", false, err
	}
	sess.noPrompt = true
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(ctx); err != nil {
			return "", false, err
		}
	}
	if app == "" {
		if app, err = sess.defaultApp(ctx, acct, false); err != nil || app == "" {
			return "", false, err
		}
	}
	st, err := sess.assetsStatus(ctx, acct, app)
	if err != nil {
		return "", false, err
	}
	return app, unsignedRefused(o, st), nil
}

// joinSizes is a size list as --image-sizes takes it.
func joinSizes(sizes []int) string {
	words := make([]string, len(sizes))
	for i, n := range sizes {
		words[i] = strconv.Itoa(n)
	}
	return strings.Join(words, ",")
}

// imagesChange is which key change ran.
type imagesChange int

const (
	imagesEnsure imagesChange = iota
	imagesRotate
	imagesDelete
)

// printImagesChange says what a key change did, as labelled lines, and
// reports whether it finished. One that did not names what it left and the
// command that finishes it: never a second rotation, which would retire the
// previous key early.
func printImagesChange(w io.Writer, app string, change imagesChange, res apiImagesResult) (complete bool) {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	defer t.Flush()
	if !res.Complete {
		printImagesPartial(t, app, change, res)
		return false
	}
	switch {
	case change == imagesDelete:
		fmt.Fprintln(t, "image keys\tdeleted\nsigned URLs\tstop within about a minute (an hour on a server that can't reach the platform)\nunsigned URLs\tkeep working at declared sizes")
	case change == imagesRotate:
		fmt.Fprintln(t, fmt.Sprintf("key\t%s\tnew\nprevious\t%s\taccepted until the next rotation\nnext\trestart %s to load CARLOS_IMAGE_KEY", res.Kid, res.PreviousKid, app))
	case !res.Created:
		fmt.Fprintln(t, fmt.Sprintf("key\t%s\tunchanged\nnext\trestart %s if it has not loaded CARLOS_IMAGE_KEY", res.Kid, app))
	default:
		fmt.Fprintln(t, fmt.Sprintf("key\t%s\tnew\nnext\trestart %s to load CARLOS_IMAGE_KEY", res.Kid, app))
	}
	return true
}

func printImagesPartial(w io.Writer, app string, change imagesChange, res apiImagesResult) {
	var left []string
	if !res.Config.OK {
		left = append(left, "config")
	}
	for _, in := range res.Instances {
		if !in.OK {
			left = append(left, in.Host)
		}
	}
	if len(left) == 0 { // every part it reached is done, and it could not list the rest
		left = []string{"instances the console could not list"}
	}
	parts, command := strings.Join(left, ", "), "carlos images key --app "+app
	if change == imagesDelete {
		fmt.Fprintln(w, fmt.Sprintf("image keys\tpartly deleted\nnot updated\t%s\nfinish with\t%s", parts, command+" --delete"))
		return
	}
	fmt.Fprintln(w, fmt.Sprintf("key\t%s\tincomplete\nnot updated\t%s\nfinish with\t%s", res.Kid, parts, command))
}

// imageURLFlags are the options of `carlos images url` as typed; "" is a
// flag not given.
type imageURLFlags struct{ W, H, Fit, Q, F string }

// options checks the flags and gives the options they ask for.
func (f imageURLFlags) options() (imageurl.Options, error) {
	var o imageurl.Options
	for _, n := range []struct {
		flag, typed string
		max         int
		to          *int
	}{{"--w", f.W, 4096, &o.W}, {"--h", f.H, 4096, &o.H}, {"--q", f.Q, 100, &o.Q}} {
		if n.typed == "" {
			continue
		}
		v, err := strconv.Atoi(n.typed)
		if err != nil || v < 1 || v > n.max {
			return o, imageFlagError(n.flag, fmt.Sprintf("a whole number from 1 to %d", n.max))
		}
		*n.to = v
	}
	switch f.Fit {
	case "", "inside": // the default is left out of a URL
	case "cover":
		o.Fit = f.Fit
	default:
		return o, imageFlagError("--fit", "inside or cover")
	}
	switch f.F {
	case "", "auto":
	case "avif", "webp", "jpeg", "png":
		o.F = f.F
	default:
		return o, imageFlagError("--f", "avif, webp, jpeg or png")
	}
	if o.W == 0 && o.H == 0 {
		return o, fmt.Errorf("say how big to make the image with --w, --h or both.")
	}
	if o.Fit == "cover" && (o.W == 0 || o.H == 0) {
		return o, fmt.Errorf("--fit cover needs both --w and --h, because it fills that exact box and crops the rest.")
	}
	return o, nil
}

func imageFlagError(flag, allowed string) error {
	return fmt.Errorf("%s must be %s.", flag, allowed)
}

// imageURL is the URL of source (a path, its query included) resized by o,
// signed when key, the value of CARLOS_IMAGE_KEY, is set.
func imageURL(o imageurl.Options, source, key string) (u string, signed bool, err error) {
	path, query, _ := strings.Cut(source, "?")
	if !imageurl.CanonicalSource(path) {
		return "", false, fmt.Errorf("the source path %s must start with / and be clean, with no doubled slashes and no . or .. parts, for example /media/avatar.jpg.", path)
	}
	if key != "" {
		k, err := imageurl.ParseKeyValue(key)
		if err != nil { // never wrapped: its text is about a secret
			return "", false, fmt.Errorf("CARLOS_IMAGE_KEY is not an image key. it should hold the value your app receives: a key id, a dot, then the key. unset it to print an unsigned URL.")
		}
		o.Sig = imageurl.Sign(k, o.WithoutSig(), path, query)
	}
	out := url.URL{Path: imageurl.Prefix + o.Canonical() + path, RawQuery: query}
	return out.String(), key != "", nil
}

// unsignedRefused reports whether every server of the app will refuse o
// unsigned, from the app's status. A size one instance may declare is not
// known to be refused, so an instance whose sizes the console cannot tell, or
// a list that stops early, answers false. Options that no size makes unsigned
// (a quality, a format, an uneven box) need no list.
func unsignedRefused(o imageurl.Options, st apiAssetsStatus) bool {
	if len(st.Instances) == 0 {
		return false
	}
	if !imageurl.UnsignedAllowed(o, []int{o.W, o.H}) {
		return true
	}
	if st.Truncated {
		return false
	}
	for _, in := range st.Instances {
		if in.Sizes == nil || imageurl.UnsignedAllowed(o, in.Sizes) {
			return false
		}
	}
	return true
}

func printImageUnsigned(w io.Writer, app string) {
	fmt.Fprintln(w, fmt.Sprintf("this URL is not signed, and %s only allows unsigned URLs at the sizes it declares, with no quality or format, so servers will refuse it. set CARLOS_IMAGE_KEY to sign it, or add the size to --image-sizes and ship again.", app))
}
