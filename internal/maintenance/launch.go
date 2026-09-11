package maintenance

import (
	"amadan.net/carlos/platform.git/launchctx"
	"io"
)

const MaxLaunchBytes = launchctx.MaxLaunchBytes

var ErrLaunch = launchctx.ErrLaunch

type LaunchContext = launchctx.LaunchContext
type ClosedCheckpoint = launchctx.ClosedCheckpoint

func ReadLaunch(r io.Reader) (LaunchContext, error)  { return launchctx.ReadLaunch(r) }
func DecodeLaunch(raw []byte) (LaunchContext, error) { return launchctx.DecodeLaunch(raw) }
func EncodeLaunch(c LaunchContext) ([]byte, error)   { return launchctx.EncodeLaunch(c) }
