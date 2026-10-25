//go:build !linux

package main

import "errors"

func realMmapWX() error { return errors.ErrUnsupported }
