package release

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Assets is a release's declaration of which URL path prefixes hold its
// content-addressed static assets (hashed bundles, images, fonts) that an
// edge may cache. ADDITIVE to schema 1: see Manifest.Assets.
//
// This type carries the declaration only. The grammar that decides which
// paths are acceptable is a separate gate and is not defined here.
type Assets struct {
	// Paths are URL path prefixes such as "/assets/".
	Paths []string `json:"paths"`
	// Sizes are the pixel sizes a page may ask the edge to resize an image
	// under Paths to without a signed URL (edge image resize spec §4,
	// `carlos ship --image-sizes`). ADDITIVE: absent on every manifest
	// written before it, and omitted when nil, so those bytes are unchanged.
	Sizes []int `json:"sizes,omitempty"`
}

// Image size grammar (edge image resize spec §4): 1 to 8 sizes, each 16 to
// 4096 pixels, none twice.
const (
	maxImageSizes = 8
	minImageSize  = 16
	maxImageSize  = 4096
)

// ValidImageSizes is the one gate for a release's declared image sizes, the
// twin of ValidAssetPaths: ship, deploy, the console's ship door and
// validateManifest all call it. nil declares nothing and is valid; a present
// but empty list is refused, since it can only come from a flag that named
// nothing. Sizes resize images in the asset folders, so they need paths.
//
// The errors are the approved copy rows IMG-3, IMG-4, IMG-5 and IMG-7
// (docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md), verbatim.
func ValidImageSizes(sizes []int, paths []string) error {
	if sizes == nil {
		return nil
	}
	if len(sizes) == 0 || len(sizes) > maxImageSizes {
		return errors.New("declare 1 to 8 image sizes, for example 48,80,112,160.")
	}
	seen := make(map[int]bool, len(sizes))
	for _, n := range sizes {
		if n < minImageSize || n > maxImageSize {
			return fmt.Errorf("image size %d must be from 16 to 4096 pixels.", n)
		}
		if seen[n] {
			return fmt.Errorf("image size %d is listed twice. list each size once.", n)
		}
		seen[n] = true
	}
	if len(paths) == 0 {
		return errors.New("image sizes need an asset folder to resize from. declare the folder your images are in with --assets, for example /media/.")
	}
	return nil
}

// maxAssetPaths and maxAssetPathBytes are the grammar's two size limits.
const (
	maxAssetPaths     = 8
	maxAssetPathBytes = 128
)

// ValidAssetPaths is the one gate for a release's asset path prefixes. Ship,
// deploy and the console's ship door all call it, and validateManifest calls
// it on every manifest write and read, so a declaration is checked the same
// way everywhere. A nil or empty list is valid and declares nothing.
//
// The grammar is byte-wise. Each path:
//   - starts and ends with "/", and is not "/" alone (that would cache every
//     page of the site);
//   - is at most 128 bytes, and is already path.Clean'd apart from its
//     trailing slash (no "//" and no "." parts);
//   - contains none of "%", "?", "#", "*" or "..".
//
// The list holds at most 8 paths, and no path is a prefix of another (a
// duplicate is a prefix of its twin). "/Assets/" and "/assets/" are distinct.
//
// The errors are the approved copy rows EAC-3 to EAC-7 (docs/superpowers/
// plans/2026-10-24-edge-asset-cache-copy.md), verbatim.
func ValidAssetPaths(paths []string) error {
	if len(paths) > maxAssetPaths {
		return errAssetPathList()
	}
	for _, p := range paths {
		if err := validAssetPath(p); err != nil {
			return err
		}
	}
	for i, a := range paths {
		for j, b := range paths {
			if i != j && strings.HasPrefix(b, a) {
				return errAssetPathList()
			}
		}
	}
	return nil
}

func errAssetPathList() error {
	return errors.New("declare at most 8 asset paths, and none inside another, such as /a/ and /a/b/. drop the extras and try again.")
}

func validAssetPath(p string) error {
	if p == "/" {
		return errors.New("asset path / would cache every page on the site. name the folder your build writes to, for example /assets/.")
	}
	if len(p) < 2 || p[0] != '/' || p[len(p)-1] != '/' {
		return fmt.Errorf("asset path %s must start and end with /. name the folder your build writes to, for example /assets/.", p)
	}
	if strings.ContainsAny(p, "%?#*") || strings.Contains(p, "..") {
		return fmt.Errorf("asset path %s cannot contain %%, ?, #, * or \"..\". write a plain folder path such as /assets/.", p)
	}
	if len(p) > maxAssetPathBytes || strings.Contains(p, "//") || path.Clean(p[:len(p)-1])+"/" != p {
		return fmt.Errorf("asset path %s must be at most 128 bytes, with no doubled slashes and no . parts. write it the way a clean folder path reads, for example /_app/immutable/.", p)
	}
	return nil
}
