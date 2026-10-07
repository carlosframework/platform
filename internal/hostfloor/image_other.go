//go:build !linux

package hostfloor

import (
	"context"
	"os"
)

func OpenProtected(string) (*os.File, error)                                  { return nil, ErrFloor }
func (d Disk) Exec(string, string, []string, []string, ...string) error       { return ErrFloor }
func (d Disk) Run(context.Context, string, string, ...string) (string, error) { return "", ErrFloor }
func ExecutingHash() (string, error)                                          { return "", ErrFloor }
