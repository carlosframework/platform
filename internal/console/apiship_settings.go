package console

import (
	"fmt"
	"net/http"

	"github.com/carlosframework/platform/internal/release"
)

// The binary ship door's release settings: the meta refusal, the re-ship
// conflict and the echo (handleAPIShip). They live here, not in apicli.go:
// the moves copy gate pins the jsonError text of that file.

// binaryMetaRefusal checks a binary or static meta part before any part is
// read: no rootfs-only field, and jit only on a release that runs (#405).
func binaryMetaRefusal(meta shipMeta) *doorRefusal {
	if len(meta.Processes) > 0 || meta.Hibernate || meta.RootfsSize != 0 {
		return &doorRefusal{Status: http.StatusBadRequest, Msg: release.ErrRootfsFieldsOnly.Error()}
	}
	if err := release.ValidateJIT(&release.Manifest{Kind: meta.Kind, JIT: meta.JIT}); err != nil {
		return &doorRefusal{Status: http.StatusBadRequest, Msg: err.Error()}
	}
	return nil
}

// refuseReshipSettings answers 409 and reports true when a re-ship of
// version ver declares a setting other than the stored one: storage, mail,
// jit, the swap demand or the asset folders. Each changes how the bytes
// run, so such a re-ship is a different release, and versions are
// immutable. The capability block has its own check above the call.
func refuseReshipSettings(w http.ResponseWriter, existing *release.Manifest, meta shipMeta, ver string) bool {
	switch {
	case existing.Stateless != meta.Stateless:
		jsonError(w, http.StatusConflict, release.ErrStorageDeclarationConflict.Error())
	case existing.Mail != meta.Mail:
		jsonError(w, http.StatusConflict, fmt.Sprintf(submissionCopy.ReshipMailDiffers, ver))
	case existing.JIT != meta.JIT:
		jsonError(w, http.StatusConflict, fmt.Sprintf(apiShipJITConflict, ver))
	default:
		return refuseSwapConflict(w, existing.Swap, meta.Swap, ver) ||
			refuseAssetsConflict(w, existing.Assets, meta.Assets, ver)
	}
	return true
}

// COPY: BJ-C4
const apiShipJITConflict = "version %s was already shipped with a different jit setting. versions are immutable, so ship under a new version"

// addReleaseSettingsEcho adds m's settings to a ship response, on both
// success paths: the capability block, storage, mail, jit, the swap demand
// and the asset folders, each only when set, so a release that sets none
// answers as before. A client that sent a setting can refuse an answer that
// does not echo it (a console that dropped the key).
func addReleaseSettingsEcho(body map[string]any, m *release.Manifest) {
	addCapabilitiesEcho(body, m.Capabilities)
	if m.Stateless {
		body["stateless"] = true
	}
	if m.Mail != "" {
		body["mail"] = m.Mail
	}
	if m.JIT {
		body["jit"] = true
	}
	addSwapEcho(body, m.Swap)
	addAssetsEcho(body, m.Assets)
}
