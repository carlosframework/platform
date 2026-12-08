package inferencebox

import (
	"crypto/ed25519"
	"errors"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// Env is what the gateway and its replicator take from the box
// environment (/etc/carlos/host.env, through the units' EnvironmentFile).
type Env struct {
	// Bucket is CARLOS_DEPLOYMENT_BUCKET, the gateway's only store.
	Bucket string
	// Region is CARLOS_DEPLOYMENT_REGION, else AWS_REGION.
	Region string
	// Endpoint is CARLOS_S3_ENDPOINT, trimmed: the variable s3compat reads
	// (preflight F11), taken through getenv so callers can test it.
	Endpoint string
	// Pub verifies the signed authority object (R1).
	Pub ed25519.PublicKey
}

// Approved copy (docs/superpowers/notes/inference-box-copy.md). The leaf
// prints its own prefix before these.
const (
	msgEnvNoStore  = "neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set; this gateway runs only on a platform box"
	msgEnvDirStore = "CARLOS_DEPLOYMENT_DIR is set but CARLOS_DEPLOYMENT_BUCKET is not; the gateway needs a deployment bucket and does not run on a directory store"
	msgEnvFleet    = "CARLOS_FLEET is set; this gateway runs only on a platform box because its store must write to the deployment bucket"
	msgEnvNoPubkey = "CARLOS_RELEASE_PUBKEY is not set; add it to /etc/carlos/host.env, then restart carlos-inference.service"
	msgEnvRoot     = "refusing to run as root: root-owned -wal or -shm files would lock carlos-inference out of its database; run this as carlos-inference"
)

var (
	errEnvNoStore  = errors.New(msgEnvNoStore)
	errEnvDirStore = errors.New(msgEnvDirStore)
	errEnvFleet    = errors.New(msgEnvFleet)
	errEnvNoPubkey = errors.New(msgEnvNoPubkey)
	errEnvRoot     = errors.New(msgEnvRoot)
)

// ReadEnv reads the environment through getenv. It refuses euid 0 first:
// root-owned -wal and -shm files would lock the gateway out of its
// database. The store is the bucket, which wins over a directory as the
// host agent's openDeployStoreEnv chooses; with no bucket this is not a
// platform box, and a fleet box (CARLOS_FLEET set) gets its own line.
//
// A CARLOS_DEPLOYMENT_DIR without a bucket is no usable store either
// (env.dir_store; Astra final P2-1). The replica would sit inside the
// shared deployment tree, which carlos-inference cannot write, and
// litestream's 0700 replica directories would break every DirStore
// listing a carlos process makes there. It stays refused until the two
// can share a directory.
//
// The public key is CARLOS_RELEASE_PUBKEY through release.ParsePublicKey,
// whose own refusal is returned for a bad value.
func ReadEnv(getenv func(string) string, euid int) (Env, error) {
	if euid == 0 {
		return Env{}, errEnvRoot
	}
	var e Env
	switch {
	case getenv("CARLOS_DEPLOYMENT_BUCKET") != "":
		e.Bucket = getenv("CARLOS_DEPLOYMENT_BUCKET")
	case getenv("CARLOS_DEPLOYMENT_DIR") != "":
		return Env{}, errEnvDirStore
	case strings.TrimSpace(getenv("CARLOS_FLEET")) != "":
		return Env{}, errEnvFleet
	default:
		return Env{}, errEnvNoStore
	}
	e.Region = getenv("CARLOS_DEPLOYMENT_REGION")
	if e.Region == "" {
		e.Region = getenv("AWS_REGION")
	}
	e.Endpoint = strings.TrimSpace(getenv("CARLOS_S3_ENDPOINT"))
	raw := getenv("CARLOS_RELEASE_PUBKEY")
	if strings.TrimSpace(raw) == "" {
		return Env{}, errEnvNoPubkey
	}
	pub, err := release.ParsePublicKey(raw, "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return Env{}, err
	}
	e.Pub = pub
	return e, nil
}
