//go:build !linux

package edge

import "github.com/carlosframework/platform/internal/hairpin"

func hairpinSupported() error { return hairpin.ErrUnsupported }
