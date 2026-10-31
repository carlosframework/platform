package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const deployEnvFlagHelp = "set an ordinary environment variable before shipping; repeat for more variables"
const deployArtifactKindError = "deploy supports binary or static artifacts"
const deployArtifactShapeError = "pass a file for a binary deploy, or one directory for a static deploy"

type deployEnvFlag []string

func (f *deployEnvFlag) String() string     { return "" }
func (f *deployEnvFlag) Set(v string) error { *f = append(*f, v); return nil }

func deployArtifactPreflight(paths []string, kind, target string) error {
	if kind != "binary" && kind != "static" {
		return errors.New(deployArtifactKindError)
	}
	if kind == "static" && len(paths) != 1 {
		return errors.New("static ship takes exactly one site directory")
	}
	if len(paths) == 0 {
		return errors.New(deployArtifactShapeError)
	}
	for _, path := range paths {
		if kind == "binary" {
			name := target
			if len(paths) > 1 {
				name = filepath.Base(path)
			}
			if !shipTargetRe.MatchString(name) {
				return fmt.Errorf("ship: invalid artifact name %q (from %s) — want a GOOS-GOARCH shape like linux-arm64 "+
					"(pass --target to name a single file explicitly)", name, path)
			}
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if (kind == "static") != info.IsDir() {
			return errors.New(deployArtifactShapeError)
		}
		if kind == "binary" && !info.Mode().IsRegular() {
			return errors.New(deployArtifactShapeError)
		}
		if strings.ContainsRune(path, 0) {
			return errors.New(deployArtifactShapeError)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}
