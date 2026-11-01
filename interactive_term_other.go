//go:build !linux && !darwin

package main

// No terminal sessions here yet: carlos run -it and carlos console refuse
// with RFS-6-C07 before they dial.

import (
	"errors"
	"io"
	"os"
)

// errTermUnsupported is RFS-6-C07.
var errTermUnsupported = errors.New("terminal sessions do not work on Windows yet. use carlos run without -it, or a macOS or Linux terminal")

type noTerm struct{}

func newTerminal(in, out *os.File) terminal { return noTerm{} }

// termSupported: sessions do not work here.
func termSupported() error { return errTermUnsupported }

func (noTerm) IsTerminal() bool                   { return false }
func (noTerm) MakeRaw() (func() error, error)     { return nil, errTermUnsupported }
func (noTerm) Size() (uint16, uint16, error)      { return 0, 0, errTermUnsupported }
func (noTerm) Resizes() (<-chan struct{}, func()) { return nil, func() {} }

// fileInput is stdin where sessions do not run: runSession refuses (C07)
// before it reads anything.
type fileInput struct{ *os.File }

func newInput(f *os.File) sessionInput { return fileInput{f} }

func (fileInput) Stop() {}

func (fileInput) Close() error { return nil }

func newOutput(f *os.File) io.Writer { return f }
