//go:build !linux

package main

import (
	"errors"
	"os"
)

func grantServiceACL(path string, serviceUID uint32) error {
	return errors.ErrUnsupported
}

func openDevboxSocket(path string, uid int) (*os.File, error) {
	return nil, errors.ErrUnsupported
}

func grantDevboxSocketACL(socket *os.File, serviceUID uint32) error {
	return errors.ErrUnsupported
}
