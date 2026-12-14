package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// shipRootfsTimeout bounds one rootfs upload: up to 2 GiB, against
// shipTimeout's 15 minutes for a binary of tens of MiB.
const shipRootfsTimeout = 75 * time.Minute

// shipOldConsoleKind is the refusal a console from before rootfs releases
// gives kind "rootfs" (internal/console/apicli.go before rootfs apps Plan 1).
const shipOldConsoleKind = `invalid kind (want "binary" or "static")`

// errShipRootfsOldConsole is RFS-1-C44.
var errShipRootfsOldConsole = errors.New("this console does not take rootfs releases yet. update the console, then ship again")

// shipRootfs is ship for a rootfs release: the meta part first, carrying
// the processes and the image's size so the console can refuse before
// reading the image, then the image as the one file part
// rootfs-linux-arm64, streamed from disk. hibernate and jit are sent only
// when true, so the meta of a release without them names neither.
func (s *apiSession) shipRootfs(ctx context.Context, a apiAcct, app, version string, b *builtRootfs, hibernate bool, label, notes string, messages ...string) (apiShipResult, error) {
	message := firstMutationMessage(messages)
	ctx, cancel := context.WithTimeout(ctx, shipRootfsTimeout)
	defer cancel()

	status, body, err := s.c.doMultipart(ctx, apiPath(a, app, "/releases"), func(mw *multipart.Writer) error {
		metaJSON, err := json.Marshal(struct {
			Version    string                     `json:"version"`
			Kind       string                     `json:"kind"`
			Label      string                     `json:"label,omitempty"`
			Notes      string                     `json:"notes,omitempty"`
			Message    string                     `json:"message,omitempty"`
			Swap       string                     `json:"swap,omitempty"`
			Processes  map[string]release.Process `json:"processes"`
			Hibernate  bool                       `json:"hibernate,omitempty"`
			Stateless  bool                       `json:"stateless,omitempty"`
			JIT        bool                       `json:"jit,omitempty"`
			RootfsSize int64                      `json:"rootfs_size"`
			Assets     *release.Assets            `json:"assets,omitempty"`
		}{version, release.KindRootfs, label, notes, message, s.shipSwap, b.procs, hibernate, b.stateless, b.jit, b.size, shipAssetsBlock(s.shipAssets, s.shipImageSizes)})
		if err != nil {
			return err
		}
		metaPart, err := mw.CreateFormField("meta")
		if err != nil {
			return err
		}
		if _, err := metaPart.Write(metaJSON); err != nil {
			return err
		}
		return writeFilePart(mw, release.RootfsArtifactKey, b.image)
	})
	if err != nil {
		return apiShipResult{}, err
	}
	switch status {
	case http.StatusCreated, http.StatusOK:
		if err := checkStatelessEcho(b.stateless, body); err != nil {
			return apiShipResult{}, err
		}
		if err := checkSwapEcho(s.shipSwap, body); err != nil {
			return apiShipResult{}, err
		}
		var out struct {
			Version    string          `json:"version"`
			BuildProbe string          `json:"build_probe"`
			Assets     *release.Assets `json:"assets"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return apiShipResult{}, fmt.Errorf("ship: malformed response: %w", err)
		}
		if err := checkAssetsEcho(s.shipAssets, s.shipImageSizes, out.Assets); err != nil {
			return apiShipResult{}, err
		}
		return apiShipResult{NoOp: status == http.StatusOK, Version: out.Version, BuildProbe: out.BuildProbe}, nil
	default:
		err := apiErrorFromBody(status, body)
		if status == http.StatusBadRequest && err.Error() == shipOldConsoleKind {
			return apiShipResult{}, errShipRootfsOldConsole
		}
		return apiShipResult{}, err
	}
}
