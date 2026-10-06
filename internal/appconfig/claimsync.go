package appconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/hostwrite"
)

var errHostWriteOptions = errors.New("appconfig: more than one hostwrite configuration")

func hostWriteOption(options []hostwrite.Config) (hostwrite.Config, error) {
	if len(options) > 1 {
		return hostwrite.Config{}, errHostWriteOptions
	}
	if len(options) == 1 {
		return options[0], nil
	}
	return hostwrite.Config{}, nil
}

func renderedIdentity(rendered []byte, defaultPresent, environmentPresent, instancePresent bool) hostwrite.Identity {
	sum := sha256.Sum256(rendered)
	return hostwrite.Identity{Config: fmt.Sprintf("sha256:%s;default=%t;environment=%t;instance=%t", hex.EncodeToString(sum[:]), defaultPresent, environmentPresent, instancePresent)}
}

func guarded(ctx context.Context, work hostwrite.Work, id hostwrite.Identity, fn func() error) error {
	if ctx == nil || work == nil {
		return hostwrite.ErrUnavailable
	}
	return work.With(ctx, id, fn)
}

type legacyHostWork struct{}

func (legacyHostWork) With(_ context.Context, _ hostwrite.Identity, fn func() error) error {
	return fn()
}

// Callbacks keeps legacy handlers for flag-off passes. Enabled passes require
// the selected handlers, which must retain the selection until their final
// effect. They run outside the config writer's flock.
type Callbacks struct {
	Restart         func(string) error
	Ack             func(ConfigAck)
	SelectedRestart hostwrite.Callback
	SelectedAck     func(context.Context, hostwrite.Selection, ConfigAck) error
	enabled         bool
}

func (c Callbacks) restart(ctx context.Context, selected hostwrite.Selection) error {
	if c.enabled {
		if c.SelectedRestart == nil {
			return hostwrite.ErrUnavailable
		}
		return c.SelectedRestart(ctx, selected)
	}
	if c.Restart == nil {
		return nil
	}
	return c.Restart(selected.Host)
}

func (c Callbacks) acknowledge(ctx context.Context, selected hostwrite.Selection, a ConfigAck) error {
	if c.enabled {
		if c.SelectedAck == nil {
			return hostwrite.ErrUnavailable
		}
		return c.SelectedAck(ctx, selected, a)
	}
	if c.Ack != nil {
		c.Ack(a)
	}
	return nil
}

func configCallbacks(work hostwrite.Work, restart func(string) error, ack func(ConfigAck), options []Callbacks) Callbacks {
	if len(options) != 0 {
		return options[0]
	}
	_, legacy := work.(legacyHostWork)
	return Callbacks{Restart: restart, Ack: ack, enabled: !legacy}
}
