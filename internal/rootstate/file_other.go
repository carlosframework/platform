//go:build !linux

package rootstate

import "os"

func OpenTrustedFile(string) (*os.File, error) { return nil, os.ErrPermission }

func OpenTrustedDir(string) (*os.File, error) { return nil, os.ErrPermission }

func OpenTrustedFileIn(*os.File, string) (*os.File, error) { return nil, os.ErrPermission }

func OpenTrustedDirFrom(string, string) (*os.File, error) { return nil, os.ErrPermission }

func OpenTrustedFileFrom(string, string) (*os.File, error) { return nil, os.ErrPermission }

func Identity(*os.File) (FileIdentity, error) { return FileIdentity{}, os.ErrPermission }

func CheckPublicConfig(*os.File) error { return os.ErrPermission }
