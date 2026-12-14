package release

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The approved image-size refusals (edge image resize copy record IMG-3,
// IMG-4, IMG-5, IMG-7), written out independently of assets.go.
const (
	img3 = "declare 1 to 8 image sizes, for example 48,80,112,160."
	img4 = "image size %d must be from 16 to 4096 pixels."
	img5 = "image size %d is listed twice. list each size once."
	img7 = "image sizes need an asset folder to resize from. declare the folder your images are in with --assets, for example /media/."
)

func TestValidImageSizesTable(t *testing.T) {
	t.Parallel()
	paths := []string{"/media/"}
	good := [][]int{nil, {16}, {4096}, {48, 80, 112, 160}, {16, 17, 18, 19, 20, 21, 22, 4096}}
	for _, s := range good {
		if err := ValidImageSizes(s, paths); err != nil {
			t.Errorf("ValidImageSizes(%v) = %v, want nil", s, err)
		}
	}
	if err := ValidImageSizes(nil, nil); err != nil {
		t.Errorf("no sizes and no paths = %v, want nil", err)
	}
	bad := []struct {
		sizes []int
		paths []string
		want  string
	}{
		{[]int{}, paths, img3},
		{[]int{16, 17, 18, 19, 20, 21, 22, 23, 24}, paths, img3},
		{[]int{15}, paths, fmt.Sprintf(img4, 15)},
		{[]int{4097}, paths, fmt.Sprintf(img4, 4097)},
		{[]int{0}, paths, fmt.Sprintf(img4, 0)},
		{[]int{-48}, paths, fmt.Sprintf(img4, -48)},
		{[]int{48, 80, 48}, paths, fmt.Sprintf(img5, 48)},
		{[]int{48}, nil, img7},
		{[]int{48}, []string{}, img7},
	}
	for _, c := range bad {
		err := ValidImageSizes(c.sizes, c.paths)
		if err == nil || err.Error() != c.want {
			t.Errorf("ValidImageSizes(%v, %v) = %v, want %q", c.sizes, c.paths, err, c.want)
		}
	}
}

// A manifest with no sizes marshals byte-for-byte as before the field: the
// golden carries no assets block at all, and an assets block with paths only
// carries no sizes key.
func TestManifestWithoutSizesIsByteIdentical(t *testing.T) {
	t.Parallel()
	m := goldenLabeledManifestValue()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != goldenLabeledManifest {
		t.Fatalf("manifest =\n%s\nwant golden\n%s", raw, goldenLabeledManifest)
	}
	m.Assets = &Assets{Paths: []string{"/media/"}}
	raw, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"assets":{"paths":["/media/"]}`) {
		t.Fatalf("paths-only assets block changed shape:\n%s", raw)
	}
}

func TestManifestSizesRoundTrip(t *testing.T) {
	t.Parallel()
	m := goldenLabeledManifestValue()
	m.Assets = &Assets{Paths: []string{"/media/"}, Sizes: []int{48, 80}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"assets":{"paths":["/media/"],"sizes":[48,80]}`) {
		t.Fatalf("marshaled manifest lacks the sizes:\n%s", raw)
	}
	var got Manifest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&got, m) {
		t.Fatalf("round trip decoded as\n%+v\nwant\n%+v", got, m)
	}
}

func TestValidateManifestRefusesBadSizes(t *testing.T) {
	t.Parallel()
	m := goldenLabeledManifestValue()
	m.Assets = &Assets{Paths: []string{"/media/"}, Sizes: []int{48, 80}}
	if err := validateManifest(m); err != nil {
		t.Fatalf("good sizes refused: %v", err)
	}
	m.Assets = &Assets{Sizes: []int{48}}
	if err := validateManifest(m); err == nil || err.Error() != img7 {
		t.Fatalf("sizes without paths: validateManifest = %v, want %q", err, img7)
	}
	m.Assets = &Assets{Paths: []string{"/media/"}, Sizes: []int{8}}
	if err := validateManifest(m); err == nil || err.Error() != fmt.Sprintf(img4, 8) {
		t.Fatalf("size 8: validateManifest = %v", err)
	}
}
