// relay.go is `carlos relay`: the platform STUN/TURN relay's own verbs
// (relay spec §3-§5). Two of them exist so far and they sit at opposite
// ends of the product:
//
//	serve    what carlos-relay.service runs. Not typed by hand.
//	keygen   mint a region master. Typed by an operator, once per region
//	         per rotation, and its output is a secret.
//
// The app-facing family (enable, status, disable, rotate, adopted) lands
// beside them later; the usage line below grows with it.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/relay"
)

const relayUsage = `usage: carlos relay <serve|keygen> [flags]

  serve   run the relay (what carlos-relay.service execs; not typed by hand)
  keygen  mint a region master: one "<kid> <base64 key> -" line for
          /etc/carlos/relay-masters and for the console's
          CARLOS_RELAY_MASTERS_<REGION> secret`

func runRelay(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, relayUsage)
		os.Exit(2)
	}
	switch args[0] {
	case "serve":
		runRelayServe(args[1:])
	case "keygen":
		runRelayKeygen(args[1:])
	case "-h", "--help", "help":
		fmt.Println(relayUsage)
	default:
		fmt.Fprintln(os.Stderr, relayUsage)
		os.Exit(2)
	}
}

// runRelayServe is the unit's entry point. SIGTERM is systemd's stop, and
// it must reach relay.Serve rather than killing the process, so the relay
// closes its allocations and flushes its last minute of metering — the
// bytes it forwarded in that minute are billable, and a hard kill loses
// them.
func runRelayServe(_ []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// A store that will not open is waited out, not died on: the unit is
	// Restart=always and systemd's start limit would park it in `failed`
	// within ten seconds, taking STUN — which needs no store — down with
	// it. Configuration errors below are fatal, because waiting fixes
	// nothing about a missing public IP or a malformed CIDR.
	store, err := relay.OpenStoreWithRetry(ctx, host.OpenDeployStore, log.Printf)
	if err != nil {
		return // ctx cancelled: systemd asked us to stop before we ever started
	}
	cfg, err := relay.ConfigFromEnv(ctx, os.Getenv, host.ReadPublicIP, host.ReadPlacementRegion, store)
	if err != nil {
		log.Fatalf("relay serve: %v", err)
	}
	// The box label is the metrics loop's, so the relay's heartbeat and its
	// hourly metering objects land under the same name every other row this
	// box publishes uses. It lives in internal/host, which internal/relay
	// does not import, so it is filled in here.
	if cfg.Box == "" {
		cfg.Box = host.BoxLabel()
	}
	if err := relay.Serve(ctx, cfg, log.Printf); err != nil {
		log.Fatalf("relay serve: %v", err)
	}
}

// runRelayKeygen prints one masters-file line: a short key id, the key, and
// "-" for "no retirement date". The key is printed once and never stored by
// this process — the operator stages it on the region's boxes and puts the
// same pair in the console's secret (spec §4).
func runRelayKeygen(_ []string) {
	key := make([]byte, relay.MasterKeyLen)
	if _, err := rand.Read(key); err != nil {
		log.Fatalf("relay keygen: %v", err)
	}
	kid := make([]byte, 4)
	if _, err := rand.Read(kid); err != nil {
		log.Fatalf("relay keygen: %v", err)
	}
	fmt.Printf("%s %s -\n", hex.EncodeToString(kid), base64.StdEncoding.EncodeToString(key))
}
