//go:build !linux

package activator

import (
	"errors"

	"github.com/carlosframework/platform/internal/hafresh"
)

// errNoKeepProof is every local-state read off Linux: the keep proof needs
// ctime, so these systems never keep a local copy of an HA host.
var errNoKeepProof = errors.New("release record: the keep proof needs Linux")

func statFileID(string) (hafresh.FileID, error) { return hafresh.FileID{}, errNoKeepProof }

func treeDigest(string, string) (string, error) { return "", errNoKeepProof }

func readRecordFile(string) ([]byte, error) { return nil, errNoKeepProof }

func readCappedFile(string, int) ([]byte, error) { return nil, errNoKeepProof }
