package main

import (
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/inferencebox"
)

// inferenceCommand is `carlos inference`, the inference gateway. The node
// is plan 3's with audience customer (R4). Plan 4 added the console verbs
// (inference_console_cmd.go, inference_console_ops.go) and their usage
// lines above plan 3's three: enable, disable, status and models for
// members; credit, credit wait, alias set, price set and authority
// recover for system operators, each branch with its usage as fallback
// (preflight F1). Plan 3's three leaves are box-local: serve and replicate
// are what carlos-inference.service and
// carlos-inference-litestream.service run, and restore confirm is typed as
// root on the gateway box. fake-vendor is box-local too, and dev only: a
// fake model provider for a dev gateway, left out of the usage.
func inferenceCommand() *clireg.Node {
	const cust, op, box = clireg.Customer, clireg.Operator, clireg.BoxLocal
	return &clireg.Node{
		Name:     "inference",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("enable", cust, runInferenceEnable),
			rawErr("disable", cust, runInferenceDisable),
			rawErr("status", cust, runInferenceStatus),
			rawErr("models", cust, runInferenceModels),
			{
				// credit is a default leaf, so its flags follow the word;
				// credit wait <id> waits again for a saved credit.
				Name:        "credit",
				Audience:    op,
				Children:    []*clireg.Node{rawErr("wait", op, runInferenceCreditWait)},
				DefaultLeaf: &clireg.Node{Audience: op, Run: clireg.RawArgsErr(runInferenceCredit)},
				DefaultOn:   clireg.OnAbsent | clireg.OnFlag,
				FallbackErr: usageFallback(infUsageCredit + "\n" + infUsageCreditWait),
			},
			{
				Name:        "alias",
				Audience:    op,
				Children:    []*clireg.Node{rawErr("set", op, runInferenceAliasSet)},
				FallbackErr: usageFallback(infUsageAlias),
			},
			{
				Name:        "price",
				Audience:    op,
				Children:    []*clireg.Node{rawErr("set", op, runInferencePriceSet)},
				FallbackErr: usageFallback(infUsagePrice),
			},
			{
				Name:        "authority",
				Audience:    op,
				Children:    []*clireg.Node{rawErr("recover", op, runInferenceRecover)},
				FallbackErr: usageFallback(infUsageAuthority),
			},
			{
				Name:     "restore",
				Audience: box,
				Children: []*clireg.Node{
					noHint(skipBare(rawErr("confirm", box, runInferenceRestoreConfirm),
						"asks the gateway on this box over its root-only socket; the answer depends on the user and the box")),
				},
				FallbackErr: usageFallback(inferencebox.UsageRestore),
			},
			noHint(skipGolden(rawErr("serve", box, runInferenceServe),
				"starts the inference gateway; it reads no arguments, -h included")),
			noHint(skipGolden(rawErr("replicate", box, runInferenceReplicate),
				"starts the inference replicator, or with -flush restores the replica; a daemon and its stop step")),
			// Dev only, and not in UsageInference: a fake model provider on
			// loopback for a dev gateway (inference_fakevendor.go).
			noHint(skipGolden(rawErr("fake-vendor", box, runInferenceFakeVendor),
				"dev only: starts a fake model provider daemon on loopback")),
		},
		FallbackErr: usageFallback(inferencebox.UsageInference),
	}
}

// usageFallback is a branch's answer to anything but a verb: help prints
// usage on stdout and returns nil (exit 0); a bare branch or an unknown
// word prints it on stderr and returns exitCode(2), which the root's
// OnError turns into the exit status (AGENTS.md "Writing Go here": a
// command returns its error).
func usageFallback(usage string) func(args, consumed []string) error {
	return func(args, _ []string) error {
		if len(args) > 0 {
			switch args[0] {
			case "-h", "--help", "help":
				fmt.Println(usage)
				return nil
			}
		}
		fmt.Fprintln(os.Stderr, usage)
		return exitCode(2)
	}
}
