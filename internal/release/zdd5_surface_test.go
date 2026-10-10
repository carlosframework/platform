package release

import (
	"context"

	"github.com/carlosframework/platform/internal/registry"
)

// Plan 5 of the zero-downtime deploys work consumes these names from plan
// 4 and from main. See internal/activator/zdd5_surface_test.go for what to
// do when this file does not compile.
var (
	_ func(context.Context, Store, string, string, string, string, string) (string, string, error) = CanonicalDemand
	_                                                                                              = StagedIdentity{Version: "", StagedPath: "", Digest: "", Demand: ""}
	_                                                                                              = Manifest{Swap: DemandHold}
	_                                                                                              = ErrStagedDigestMismatch
	_ func(registry.Route) bool                                                                    = SidecarAdoptable

	_                                                          = Generations{Schema: 1, Hosts: map[string][]string{}}
	_ func(string) string                                      = GenerationsPath
	_ func(string) (*Generations, error)                       = ReadGenerations
	_ func(string, Generations) error                          = WriteGenerations
	_ func(string, func() ([]registry.Route, error)) PinSource = GenerationPins
	_ func(string, []registry.Route) (StagedPaths, error)      = BoxPins
	_ func(string) (string, error)                             = FileSHA256
	_ func(string, string) (*Refusal, error)                   = ReadRefusal // main, 9e628024
	_                                                          = ChannelPointer{}.PromotedAt
	_                                                          = Refusal{}.Version

	// Added by the controller: plan 4's sweep pin reader.
	_ func(string, string) (map[string]bool, error) = GenerationVersions
)
