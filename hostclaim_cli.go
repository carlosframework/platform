package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/awsinv"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostresolve"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	boxops "github.com/carlosframework/platform/internal/ops"
)

func hostClaimEnabled(raw string) bool { return strings.TrimSpace(raw) != "" }

type hostResolveOptions struct {
	Host    string
	Action  string
	Box     string
	Yes     bool
	Console string
}

// runOps leaves the existing box-side ops surface byte-for-byte alone while
// the claim feature is off. The remote host family only exists behind the
// explicit deployment flag.
func runOps(args []string) {
	if hostClaimEnabled(os.Getenv("CARLOS_HOST_CLAIM")) && len(args) > 0 && args[0] == "host" {
		runOpsHost(args[1:])
		return
	}
	boxops.Run(args)
}

func parseHostResolve(args []string) (hostResolveOptions, error) {
	var o hostResolveOptions
	if len(args) == 0 || args[0] != "resolve" {
		return o, errors.New("usage: carlos ops host resolve <host> --declare-lost <box> [--yes] [--console <url>]")
	}
	args = args[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--yes":
			o.Yes = true
		case a == "--declare-lost" || a == "--readmit":
			if o.Action != "" {
				return o, errors.New("--declare-lost and --readmit are mutually exclusive")
			}
			v, err := next()
			if err != nil {
				return o, err
			}
			o.Action, o.Box = strings.TrimPrefix(a, "--"), v
		case a == "--console":
			v, err := next()
			if err != nil {
				return o, err
			}
			o.Console = v
		case strings.HasPrefix(a, "--console="):
			o.Console = strings.TrimPrefix(a, "--console=")
		case strings.HasPrefix(a, "-"):
			return o, fmt.Errorf("unknown option %q", a)
		case o.Host == "":
			o.Host = a
		default:
			return o, fmt.Errorf("unexpected argument %q", a)
		}
	}
	if o.Host == "" || o.Action == "" || o.Box == "" {
		return o, errors.New("resolve needs a host and exactly one of --declare-lost <box> or --readmit <box>")
	}
	return o, nil
}

func runOpsHost(args []string) {
	o, err := parseHostResolve(args)
	if err != nil {
		log.Fatal(err)
	}
	sess := requireDeployAPISession(o.Console)
	if err := sess.resolveHost(context.Background(), o); err != nil {
		log.Fatal(err)
	}
}

func (s *apiSession) inspectHostResolve(ctx context.Context, o hostResolveOptions) error {
	status, body, err := s.postJSON(ctx, "/api/cli/ops/hosts/"+url.PathEscape(o.Host)+"/resolve/inspect", map[string]any{
		"action": o.Action, "box": o.Box, "confirmed": o.Yes,
	})
	if err != nil {
		return err
	}
	if status != 200 {
		return apiErrorFromBody(status, body)
	}
	return nil
}

func (s *apiSession) resolveHost(ctx context.Context, o hostResolveOptions) error {
	base := "/api/cli/ops/hosts/" + url.PathEscape(o.Host) + "/resolve"
	status, body, err := s.postJSON(ctx, base+"/inspect", map[string]any{"action": o.Action, "box": o.Box})
	if err != nil {
		return err
	}
	if status != 200 {
		return apiErrorFromBody(status, body)
	}
	if o.Action == "readmit" {
		var request map[string]any
		if err = json.Unmarshal(body, &request); err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, string(body))
		if !o.Yes {
			fmt.Fprint(os.Stdout, "Readmit this exact enrollment and revision? Type readmit: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if strings.TrimSpace(line) != "readmit" {
				return errors.New("readmission not confirmed")
			}
		}
		request["action"] = "readmit"
		status, body, err = s.postJSON(ctx, base, request)
	} else {
		var inspection hostresolve.Inspection
		if err = json.Unmarshal(body, &inspection); err != nil {
			return err
		}
		c := inspection.Details
		// TLS-authenticated console response; the console verifies its unchanged
		// signed envelope on submission. The client does not call this AWS proof.
		fmt.Fprintln(os.Stdout, string(body))
		fmt.Fprintln(os.Stdout, "Confirm that compute remains fenced, any restart will be cold through quarantine, and the listed storage was destroyed if asserted. Type the declaration ID:")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(line) != c.ID {
			return errors.New("fencing attestation not confirmed")
		}
		// --yes does not silently attest facts about compute or disks.
		api, err := awsinv.NewEC2Reader(ctx, c.Cloud.Region)
		if err != nil {
			return err
		}
		observation, err := hostfence.ObserveForChallenge(ctx, api, c, time.Now)
		if err != nil {
			return err
		}
		submission := hostfence.Submission{Challenge: inspection.Challenge, Observation: observation, RequestID: observation.RequestID, Confirmation: c.ID, Attestation: hostfence.OperatorAttestation{MaintainComputeFence: true, ColdQuarantineStartOnly: true, Disks: c.Consequences.DestroyedStorageAssertion}}
		status, body, err = s.postJSON(ctx, base, map[string]any{"action": o.Action, "submission": submission})
	}
	if err != nil {
		return err
	}
	if status != 200 {
		return apiErrorFromBody(status, body)
	}
	fmt.Fprintln(os.Stdout, string(body))
	return nil
}
