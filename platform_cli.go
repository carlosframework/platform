package main

// `carlos platform customers` and `carlos platform credentials mint`: a
// platform account creates, lists, shows and changes the customer accounts
// it runs, and mints a short-lived credential for one of them, through the
// platform doors (internal/console/apiplatformcustomers.go,
// apiplatformcredentials.go; platform accounts spec §6.1, §6.2, §9.3).
// Customer deletion is slice 2 (Paul r3), so there is no delete verb.
//
// Sessions come from resolveMode, so a platform's own server needs no login:
// CARLOS_SERVICE_TOKEN (its platform credential) with CARLOS_CONSOLE.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/domains"
)

// platformCustomerView, platformUsageView, platformCustomerList,
// platformCreateReply and platformCredentialReply mirror the console doors'
// replies. Plan is empty for a customer with no plan row (a console with no
// plan catalog), and such a customer has no usage.
type platformCustomerView struct {
	Account    string              `json:"account"`
	Name       string              `json:"name"`
	Ref        string              `json:"ref,omitempty"`
	Plan       string              `json:"plan,omitempty"`
	PlanSource string              `json:"plan_source,omitempty"`
	Claimed    bool                `json:"claimed"`
	CreatedAt  time.Time           `json:"created_at"`
	Usage      []platformUsageView `json:"usage"`
}

// platformUsageView is one cap's usage in its current period. Level is the
// console's capLevel: ok, warn, over or ceiling.
type platformUsageView struct {
	Cap       string     `json:"cap"`
	Used      int64      `json:"used"`
	Limit     int64      `json:"limit"`
	Level     string     `json:"level"`
	GraceEnds *time.Time `json:"grace_ends,omitempty"`
}

// platformCustomerList is the list door's reply. Count is what counts
// against MaxCustomers: live customers and unfinished creates.
type platformCustomerList struct {
	Platform     string                 `json:"platform"`
	MaxCustomers int                    `json:"max_customers"`
	Count        int                    `json:"count"`
	Customers    []platformCustomerView `json:"customers"`
}

// platformCreateReply is the create door's reply: created is false when
// the ref was already held, and Customer is that account.
type platformCreateReply struct {
	Created  bool                 `json:"created"`
	Customer platformCustomerView `json:"customer"`
}

type platformCredentialReply struct {
	Token     string    `json:"token"`
	Account   string    `json:"account"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	App       string    `json:"app"`
	Rungs     []string  `json:"rungs"`
	ExpiresAt time.Time `json:"expires_at"`
}

// The requests leave out what was not passed: the console reads an empty
// field as "not given".
type createPlatformCustomerRequest struct {
	Name string `json:"name"`
	Ref  string `json:"ref,omitempty"`
	Plan string `json:"plan,omitempty"`
}

type updatePlatformCustomerRequest struct {
	Name   string `json:"name,omitempty"`
	Plan   string `json:"plan,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type platformCredentialRequest struct {
	Role       string   `json:"role"`
	App        string   `json:"app,omitempty"`
	Rungs      []string `json:"rungs,omitempty"`
	TTLSeconds int64    `json:"ttl_seconds"`
}

// platformUsage is what `carlos platform` prints bare or for an unknown
// word: command syntax, and CreateRetry. Each verb's -h lists its flags,
// --console among them.
const platformUsage = `usage: carlos platform customers <create|list|show|update> --platform <sqid>
       carlos platform credentials mint --platform <sqid>

  customers create --name <name> [--ref <ref>] [--plan <plan>] [--json]
  customers list [--json]
  customers show (--customer <sqid> | --ref <ref>) [--json]
  customers update (--customer <sqid> | --ref <ref>)
                   [--name <name>] [--plan <plan>] [--reason <text>]
  credentials mint (--customer <sqid> | --ref <ref>) [--role publish|deploy]
                   [--app <app>] [--rungs <a,b>] [--ttl <duration>] [--json]

` + cliPlatformCopyCreateRetry + "\n"

// platformCommand is `carlos platform`. Each leaf returns its errors, and
// OnError prints one as "platform customers show: <error>" (stderr, exit
// 1); a bare or unknown word prints platformUsage (stderr, exit 1).
func platformCommand() *clireg.Node {
	const cust = clireg.Customer
	exit := func() { os.Exit(1) }
	usage := func(args, consumed []string) {
		fmt.Fprint(os.Stderr, platformUsage)
		exit()
	}
	leaf := func(name string, f func([]string) error) *clireg.Node {
		return &clireg.Node{Name: name, Audience: cust, Run: clireg.RawArgsErr(f)}
	}
	return &clireg.Node{
		Name:     "platform",
		Audience: cust,
		Children: []*clireg.Node{
			{
				Name:     "customers",
				Audience: cust,
				Children: []*clireg.Node{
					leaf("create", runPlatformCustomersCreate),
					leaf("list", runPlatformCustomersList),
					leaf("show", runPlatformCustomersShow),
					leaf("update", runPlatformCustomersUpdate),
				},
				Fallback: usage,
			},
			{
				Name:     "credentials",
				Audience: cust,
				Children: []*clireg.Node{leaf("mint", runPlatformCredentialsMint)},
				Fallback: usage,
			},
		},
		Fallback: usage,
		OnError: func(path []string, err error) {
			log.Printf("%s: %v", strings.Join(path, " "), err)
			exit()
		},
	}
}

// platformLeaf runs a verb with no session yet: -h's ErrHelp is not an
// error (usage on stdout, exit 0).
func platformLeaf(f func(context.Context, *apiSession, []string, io.Writer) error, args []string) error {
	err := f(context.Background(), nil, args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func runPlatformCustomersCreate(args []string) error {
	return platformLeaf(runPlatformCustomersCreateWithSession, args)
}

func runPlatformCustomersList(args []string) error {
	return platformLeaf(runPlatformCustomersListWithSession, args)
}

func runPlatformCustomersShow(args []string) error {
	return platformLeaf(runPlatformCustomersShowWithSession, args)
}

func runPlatformCustomersUpdate(args []string) error {
	return platformLeaf(runPlatformCustomersUpdateWithSession, args)
}

func runPlatformCredentialsMint(args []string) error {
	return platformLeaf(runPlatformCredentialsMintWithSession, args)
}

// platformFlags are the flags every platform verb shares: --platform and
// --console always, --customer/--ref on the verbs that act on one
// customer, --json where the verb prints a reply.
type platformFlags struct {
	command  string // "platform customers show", for NeedsConsole
	fs       *flag.FlagSet
	platform *string
	customer *string
	ref      *string
	console  *string
	asJSON   *bool
}

func newPlatformFlags(command string, out io.Writer, handle, withJSON bool) *platformFlags {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(out)
	pf := &platformFlags{command: command, fs: fs}
	pf.platform = fs.String("platform", "", cliPlatformCopyFlagPlatform)
	if handle {
		pf.customer = fs.String("customer", "", cliPlatformCopyFlagCustomer)
		pf.ref = fs.String("ref", "", cliPlatformCopyFlagRef)
	}
	if withJSON {
		pf.asJSON = fs.Bool("json", false, cliPlatformCopyFlagJSON)
	}
	pf.console = consoleOption(fs, "console origin to use")
	fs.Usage = flagUsage(fs, "")
	return pf
}

// parse reads args and checks what can be checked before anything is
// sent: no stray argument, a --platform sqid, and on a one-customer verb
// exactly one of --customer (a sqid) and --ref.
func (pf *platformFlags) parse(args []string) error {
	if err := pf.fs.Parse(args); err != nil {
		return err
	}
	if pf.fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", pf.fs.Arg(0))
	}
	p, err := platformSqidFlag("--platform", *pf.platform)
	if err != nil {
		return err
	}
	*pf.platform = p
	if pf.customer == nil {
		return nil
	}
	*pf.customer, *pf.ref = strings.TrimSpace(*pf.customer), strings.TrimSpace(*pf.ref)
	switch {
	case *pf.customer != "" && *pf.ref != "":
		return errors.New(cliPlatformCopyOneHandle)
	case *pf.customer == "" && *pf.ref == "":
		return errors.New(cliPlatformCopyNoHandle)
	case *pf.customer != "":
		_, err := platformSqidFlag("--customer", *pf.customer)
		return err
	}
	return nil
}

func (pf *platformFlags) wantJSON() bool { return pf.asJSON != nil && *pf.asJSON }

// session is sess, or the console session the platform doors need. The
// "using" banner is left out under --json, so stdout is the JSON alone.
func (pf *platformFlags) session(sess *apiSession, out io.Writer) (*apiSession, error) {
	if sess != nil {
		return sess, nil
	}
	sess, err := requirePlatformAPISession(*pf.console, pf.command)
	if err != nil {
		return nil, err
	}
	if !pf.wantJSON() {
		printUsing(out, sess)
	}
	return sess, nil
}

// platformSqidFlag checks a flag that names an account by sqid.
func platformSqidFlag(name, raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", fmt.Errorf(cliPlatformCopySqidRequired, name)
	}
	if !domains.ValidSqid(v) {
		return "", fmt.Errorf(cliPlatformCopySqidInvalid, name, v)
	}
	return v, nil
}

// customerHandle resolves --customer or --ref to the customer's sqid. A --ref
// goes through the list door's ?ref= lookup, whose view is returned too; a
// --customer returns no view.
func (pf *platformFlags) customerHandle(ctx context.Context, sess *apiSession) (string, *platformCustomerView, error) {
	if *pf.customer != "" {
		return *pf.customer, nil, nil
	}
	list, _, err := sess.platformCustomers(ctx, *pf.platform, *pf.ref)
	if err != nil {
		return "", nil, err
	}
	if len(list.Customers) == 0 {
		return "", nil, fmt.Errorf(cliPlatformCopyNoRef, *pf.ref)
	}
	v := list.Customers[0]
	return v.Account, &v, nil
}

// printPlatformJSON prints a door's reply as it came, indented.
func printPlatformJSON(out io.Writer, body []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, bytes.TrimSpace(body), "", "  "); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	buf.WriteByte('\n')
	_, err := out.Write(buf.Bytes())
	return err
}

func runPlatformCustomersCreateWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	pf := newPlatformFlags("platform customers create", out, false, true)
	name := pf.fs.String("name", "", cliPlatformCopyFlagName)
	ref := pf.fs.String("ref", "", cliPlatformCopyFlagCreateRef)
	plan := pf.fs.String("plan", "", cliPlatformCopyFlagPlan)
	if err := pf.parse(args); err != nil {
		return err
	}
	sess, err := pf.session(sess, out)
	if err != nil {
		return err
	}
	req := createPlatformCustomerRequest{Name: strings.TrimSpace(*name), Ref: strings.TrimSpace(*ref), Plan: strings.TrimSpace(*plan)}
	res, body, err := sess.createPlatformCustomer(ctx, *pf.platform, req)
	if err != nil {
		return err
	}
	if pf.wantJSON() {
		return printPlatformJSON(out, body)
	}
	c := res.Customer
	switch {
	case !res.Created:
		fmt.Fprintf(out, cliPlatformCopyExists+"\n", c.Name, c.Account, c.Ref)
	case c.Plan == "":
		fmt.Fprintf(out, cliPlatformCopyCreatedNoPlan+"\n", c.Name, c.Account)
	default:
		fmt.Fprintf(out, cliPlatformCopyCreated+"\n", c.Name, c.Account, c.Plan)
	}
	return nil
}

func runPlatformCustomersListWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	pf := newPlatformFlags("platform customers list", out, false, true)
	if err := pf.parse(args); err != nil {
		return err
	}
	sess, err := pf.session(sess, out)
	if err != nil {
		return err
	}
	list, body, err := sess.platformCustomers(ctx, *pf.platform, "")
	if err != nil {
		return err
	}
	if pf.wantJSON() {
		return printPlatformJSON(out, body)
	}
	printPlatformCustomerList(out, list)
	return nil
}

func runPlatformCustomersShowWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	pf := newPlatformFlags("platform customers show", out, true, true)
	if err := pf.parse(args); err != nil {
		return err
	}
	sess, err := pf.session(sess, out)
	if err != nil {
		return err
	}
	customer, _, err := pf.customerHandle(ctx, sess)
	if err != nil {
		return err
	}
	v, body, err := sess.platformCustomer(ctx, *pf.platform, customer)
	if err != nil {
		return err
	}
	if pf.wantJSON() {
		return printPlatformJSON(out, body)
	}
	printPlatformCustomer(out, v)
	return nil
}

// runPlatformCustomersUpdateWithSession changes a customer's name, plan or
// both. The confirmation names the customer as it was, so with --customer
// it reads the customer first; a --ref lookup has already read it.
func runPlatformCustomersUpdateWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	pf := newPlatformFlags("platform customers update", out, true, false)
	name := pf.fs.String("name", "", cliPlatformCopyFlagName)
	plan := pf.fs.String("plan", "", cliPlatformCopyFlagPlan)
	reason := pf.fs.String("reason", "", cliPlatformCopyFlagReason)
	if err := pf.parse(args); err != nil {
		return err
	}
	sess, err := pf.session(sess, out)
	if err != nil {
		return err
	}
	customer, before, err := pf.customerHandle(ctx, sess)
	if err != nil {
		return err
	}
	if before == nil {
		v, _, err := sess.platformCustomer(ctx, *pf.platform, customer)
		if err != nil {
			return err
		}
		before = &v
	}
	req := updatePlatformCustomerRequest{Name: strings.TrimSpace(*name), Plan: strings.TrimSpace(*plan), Reason: strings.TrimSpace(*reason)}
	after, err := sess.updatePlatformCustomer(ctx, *pf.platform, customer, req)
	if err != nil {
		return err
	}
	if req.Name != "" {
		fmt.Fprintf(out, cliPlatformCopyRenamed+"\n", before.Name, after.Account, after.Name)
	}
	if req.Plan != "" {
		fmt.Fprintf(out, cliPlatformCopyReplanned+"\n", after.Name, after.Account, after.Plan)
	}
	return nil
}

func runPlatformCredentialsMintWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	pf := newPlatformFlags("platform credentials mint", out, true, true)
	role := pf.fs.String("role", "publish", cliPlatformCopyFlagRole)
	app := pf.fs.String("app", "", cliPlatformCopyFlagApp)
	rungs := pf.fs.String("rungs", "", cliPlatformCopyFlagRungs)
	ttl := pf.fs.Duration("ttl", time.Hour, cliPlatformCopyFlagTTL)
	if err := pf.parse(args); err != nil {
		return err
	}
	sess, err := pf.session(sess, out)
	if err != nil {
		return err
	}
	customer, _, err := pf.customerHandle(ctx, sess)
	if err != nil {
		return err
	}
	req := platformCredentialRequest{Role: strings.TrimSpace(*role), App: strings.TrimSpace(*app),
		Rungs: commaList(*rungs), TTLSeconds: platformTTLSeconds(*ttl)}
	res, body, err := sess.mintPlatformCredential(ctx, *pf.platform, customer, req)
	if err != nil {
		return err
	}
	if pf.wantJSON() {
		return printPlatformJSON(out, body)
	}
	if res.Role == "deploy" {
		fmt.Fprintf(out, cliPlatformCopyMintedDeploy+"\n", res.App, res.Name, res.Account)
	} else {
		fmt.Fprintf(out, cliPlatformCopyMintedPublish+"\n", res.Name, res.Account)
	}
	printPlatformRows(out, "  ", [][]string{
		{cliPlatformCopyLabelValidUntil, res.ExpiresAt.UTC().Format("2 January 2006 15:04") + " UTC"},
		{cliPlatformCopyMintedToken, res.Token},
	})
	_, err = fmt.Fprintf(out, cliPlatformCopyMintedUse+"\n", res.Account)
	return err
}

// platformTTLSeconds is --ttl as the door's ttl_seconds, never 0: the door
// reads 0 as its default hour, so a --ttl of 0 or less goes as -1 and a
// part second rounds up, and the door refuses either with its own sentence
// (cred.ttl) rather than minting a credential that lives longer than asked.
func platformTTLSeconds(d time.Duration) int64 {
	if d <= 0 {
		return -1
	}
	return int64((d + time.Second - 1) / time.Second)
}

// ---- output -------------------------------------------------------------------

// printPlatformRows prints rows as columns, each line indented: every cell
// but a line's last is padded to its column's widest cell plus two spaces,
// so a block lines up on its own and no line ends in spaces (the Task 1
// mocks' rule).
func printPlatformRows(w io.Writer, indent string, rows [][]string) {
	var widths []int
	for _, row := range rows {
		for i, cell := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	for _, row := range rows {
		var b strings.Builder
		b.WriteString(indent)
		for i, cell := range row {
			b.WriteString(cell)
			if i < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)+2))
			}
		}
		fmt.Fprintln(w, b.String())
	}
}

// usageRank orders cap levels: ok, then near (warn), then over (over and
// ceiling, the console's capLevel.over).
func usageRank(level string) int {
	switch level {
	case "over", "ceiling":
		return 2
	case "warn":
		return 1
	}
	return 0
}

// worstUsage is a customer's worst usage rank and the first cap at it.
func worstUsage(v platformCustomerView) (int, string) {
	rank, name := 0, ""
	for _, u := range v.Usage {
		if r := usageRank(u.Level); r > rank {
			rank, name = r, u.Cap
		}
	}
	return rank, name
}

// capLabel is a cap's name as people read it: the approved plan labels,
// and CapPDF. A cap this binary does not know shows its id.
func capLabel(id string) string {
	switch id {
	case "running_things":
		return cliPlanCopyLimitRunning
	case "storage":
		return cliPlanCopyLimitStorage
	case "email":
		return cliPlanCopyLimitEmail
	case "bandwidth":
		return cliPlanCopyLimitBandwidth
	case "pdf":
		return cliPlatformCopyCapPDF
	case "awake_hours":
		return cliPlanCopyLimitAwake
	case "sidecars":
		return cliPlanCopyLimitSidecars
	case "custom_domains":
		return cliPlanCopyLimitDomains
	}
	return id
}

// capAmount renders one usage number: sizes in GB or MB, counts as they are.
func capAmount(id string, n int64) string {
	if id == "storage" || id == "bandwidth" {
		return planBytes(n)
	}
	return strconv.FormatInt(n, 10)
}

func platformYesNo(b bool) string {
	if b {
		return cliPlatformCopyYes
	}
	return cliPlatformCopyNo
}

// printPlatformCustomerList prints the list: a heading with the count, the
// cap and the problems (over, then near, each only when there are any),
// then a table. PLAN and USAGE are there only when a customer has a plan.
func printPlatformCustomerList(w io.Writer, list platformCustomerList) {
	if len(list.Customers) == 0 {
		fmt.Fprintln(w, cliPlatformCopyListEmpty)
		return
	}
	over, near := 0, 0
	plans := false
	for _, c := range list.Customers {
		switch rank, _ := worstUsage(c); rank {
		case 2:
			over++
		case 1:
			near++
		}
		plans = plans || c.Plan != ""
	}
	heading := fmt.Sprintf(cliPlatformCopyListHeading, list.Count, list.MaxCustomers)
	if over > 0 {
		heading += fmt.Sprintf(cliPlatformCopyListOver, over)
	}
	if near > 0 {
		heading += fmt.Sprintf(cliPlatformCopyListNear, near)
	}
	fmt.Fprintln(w, heading)
	head := []string{cliPlatformCopyColAccount, cliPlatformCopyColName, cliPlatformCopyColRef}
	if plans {
		head = append(head, cliPlatformCopyColPlan, cliPlatformCopyColOwned, cliPlatformCopyColUsage)
	} else {
		head = append(head, cliPlatformCopyColOwned)
	}
	rows := [][]string{head}
	for _, c := range list.Customers {
		row := []string{c.Account, c.Name, orDash(c.Ref)}
		if !plans {
			rows = append(rows, append(row, platformYesNo(c.Claimed)))
			continue
		}
		usage := "-"
		if c.Plan != "" {
			switch rank, id := worstUsage(c); rank {
			case 2:
				usage = fmt.Sprintf(cliPlatformCopyUsageOver, capLabel(id))
			case 1:
				usage = fmt.Sprintf(cliPlatformCopyUsageNear, capLabel(id))
			default:
				usage = cliPlatformCopyUsageOK
			}
		}
		rows = append(rows, append(row, orDash(c.Plan), platformYesNo(c.Claimed), usage))
	}
	printPlatformRows(w, "", rows)
}

// printPlatformCustomer prints one customer: a heading with its state (the
// worst usage row; the bare name for a customer with no plan), its label
// block, and its usage rows, problems first.
func printPlatformCustomer(w io.Writer, v platformCustomerView) {
	heading := cliPlatformCopyShowHeading
	if v.Plan != "" {
		switch rank, _ := worstUsage(v); rank {
		case 2:
			heading = cliPlatformCopyShowOver
		case 1:
			heading = cliPlatformCopyShowNear
		default:
			heading = cliPlatformCopyShowOK
		}
	}
	fmt.Fprintf(w, heading+"\n", v.Name, v.Account)
	var rows [][]string
	if v.Plan != "" {
		rows = append(rows, []string{cliPlatformCopyLabelPlan, v.Plan})
	}
	if v.Ref != "" {
		rows = append(rows, []string{cliPlatformCopyLabelRef, v.Ref})
	}
	rows = append(rows,
		[]string{cliPlatformCopyLabelOwned, platformYesNo(v.Claimed)},
		[]string{cliPlatformCopyLabelCreated, v.CreatedAt.UTC().Format("2 January 2006")})
	printPlatformRows(w, "  ", rows)
	if v.Plan == "" || len(v.Usage) == 0 {
		return
	}
	usage := slices.Clone(v.Usage)
	slices.SortStableFunc(usage, func(a, b platformUsageView) int { return usageRank(b.Level) - usageRank(a.Level) })
	rows = rows[:0]
	for _, u := range usage {
		row := []string{capLabel(u.Cap), fmt.Sprintf(cliPlatformCopyUsageRow, capAmount(u.Cap, u.Used), capAmount(u.Cap, u.Limit))}
		switch usageRank(u.Level) {
		case 2:
			if u.GraceEnds != nil {
				row = append(row, fmt.Sprintf(cliPlatformCopyUsageOverLimit, u.GraceEnds.UTC().Format("2 January 2006")))
			}
		case 1:
			row = append(row, cliPlatformCopyUsageNearLimit)
		}
		rows = append(rows, row)
	}
	fmt.Fprintln(w, cliPlatformCopyUsageHeading)
	printPlatformRows(w, "  ", rows)
}

// ---- the doors ----------------------------------------------------------------

func platformCustomersPath(platform string) string {
	return "/api/cli/platform/" + url.PathEscape(platform) + "/customers"
}

func platformCustomerPath(platform, customer string) string {
	return platformCustomersPath(platform) + "/" + url.PathEscape(customer)
}

// platformCustomers lists the platform's customers, or with ref the one
// holding it. Each door method returns the reply and its body, for --json.
func (s *apiSession) platformCustomers(ctx context.Context, platform, ref string) (platformCustomerList, []byte, error) {
	path := platformCustomersPath(platform)
	if ref != "" {
		path += "?ref=" + url.QueryEscape(ref)
	}
	status, body, err := s.getJSON(ctx, path)
	var out platformCustomerList
	return out, body, decodePlatformReply(status, body, err, &out)
}

func (s *apiSession) platformCustomer(ctx context.Context, platform, customer string) (platformCustomerView, []byte, error) {
	status, body, err := s.getJSON(ctx, platformCustomerPath(platform, customer))
	var out platformCustomerView
	return out, body, decodePlatformReply(status, body, err, &out)
}

// createPlatformCustomer answers 201 for a new account and 200 for a ref
// already held; both are a reply.
func (s *apiSession) createPlatformCustomer(ctx context.Context, platform string, req createPlatformCustomerRequest) (platformCreateReply, []byte, error) {
	status, body, err := s.postJSON(ctx, platformCustomersPath(platform), req)
	if status == http.StatusCreated {
		status = http.StatusOK
	}
	var out platformCreateReply
	return out, body, decodePlatformReply(status, body, err, &out)
}

func (s *apiSession) updatePlatformCustomer(ctx context.Context, platform, customer string, req updatePlatformCustomerRequest) (platformCustomerView, error) {
	status, body, err := s.patchJSON(ctx, platformCustomerPath(platform, customer), req)
	var out platformCustomerView
	return out, decodePlatformReply(status, body, err, &out)
}

// mintPlatformCredential answers 201 with the credential.
func (s *apiSession) mintPlatformCredential(ctx context.Context, platform, customer string, req platformCredentialRequest) (platformCredentialReply, []byte, error) {
	status, body, err := s.postJSON(ctx, platformCustomerPath(platform, customer)+"/credentials", req)
	if status == http.StatusCreated {
		status = http.StatusOK
	}
	var out platformCredentialReply
	return out, body, decodePlatformReply(status, body, err, &out)
}
