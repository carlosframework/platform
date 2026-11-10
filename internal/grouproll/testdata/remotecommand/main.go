// Command remotecommand is the Go builder behind the operator document's
// Python witnesses (scripts/region_group_document_test.py with
// GROUPROLL_GO_REMOTE_COMMAND set): it reads one remote_command request,
// {"verb", "sha256", "transaction", "permit", "nonce"} as JSON on stdin,
// and writes grouproll.RemoteCommand's command to stdout. A refusal exits
// 3 with its key on stderr. Test-only; built by
// internal/provision's TestRegionGroupDocumentGoBuilder.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/grouproll"
)

func main() {
	var req struct {
		Verb        string         `json:"verb"`
		SHA256      string         `json:"sha256"`
		Transaction string         `json:"transaction"`
		Permit      map[string]any `json:"permit"`
		Nonce       string         `json:"nonce"`
		// Peers is drain's acknowledgement list; absent stays nil (the
		// builder refuses a drain without one).
		Peers []string `json:"peers"`
	}
	dec := json.NewDecoder(os.Stdin)
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	permit, err := integers(req.Permit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	args := grouproll.BoxArgs{SHA256: req.SHA256, Transaction: req.Transaction, Peers: req.Peers}
	if req.Permit != nil {
		args.Permit = permit.(map[string]any)
	}
	command, err := grouproll.RemoteCommand(req.Verb, args, req.Nonce)
	if err != nil {
		var r grouproll.Refusal
		if errors.As(err, &r) {
			fmt.Fprintln(os.Stderr, r.Key)
			os.Exit(3)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Stdout.WriteString(command)
}

// integers turns the decoder's numbers into int64, as Python's json.loads
// gives ints; any other number is refused, as the permit encoder would.
func integers(v any) (any, error) {
	switch x := v.(type) {
	case json.Number:
		return x.Int64()
	case map[string]any:
		for k, e := range x {
			n, err := integers(e)
			if err != nil {
				return nil, err
			}
			x[k] = n
		}
	case []any:
		for i, e := range x {
			n, err := integers(e)
			if err != nil {
				return nil, err
			}
			x[i] = n
		}
	}
	return v, nil
}
