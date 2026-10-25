package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// rootfsTestBuilt is a builtRootfs whose image is a file of image bytes, as
// buildRootfs leaves it for shipRootfs.
func rootfsTestBuilt(t *testing.T, image []byte, jit bool) *builtRootfs {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rootfs.squashfs")
	if err := os.WriteFile(p, image, 0o600); err != nil {
		t.Fatal(err)
	}
	return &builtRootfs{
		procs: map[string]release.Process{"web": {Command: []string{"/usr/bin/shop", "serve"}}},
		image: p, size: int64(len(image)), jit: jit,
	}
}

type rootfsTestPart struct {
	name, file string
	body       []byte
}

// rootfsTestConsole answers every ship with status and body, recording each
// part it read.
func rootfsTestConsole(t *testing.T, status int, body any) (*httptest.Server, *[]rootfsTestPart) {
	t.Helper()
	var parts []rootfsTestPart
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("request was not multipart: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("reading part: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			b, err := io.ReadAll(part)
			if err != nil {
				t.Errorf("reading part body: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			parts = append(parts, rootfsTestPart{part.FormName(), part.FileName(), b})
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(ts.Close)
	return ts, &parts
}

func TestAPISessionShipRootfsSendsMetaThenTheImage(t *testing.T) {
	image := bytes.Repeat([]byte("squashfs image bytes "), 1000)
	for _, c := range []struct {
		name           string
		hibernate, jit bool
		want           []string
	}{
		{"plain", false, false, []string{"kind", "processes", "rootfs_size", "version"}},
		{"hibernate", true, false, []string{"hibernate", "kind", "processes", "rootfs_size", "version"}},
		{"jit", false, true, []string{"jit", "kind", "processes", "rootfs_size", "version"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts, parts := rootfsTestConsole(t, http.StatusCreated, map[string]any{
				"result": "shipped", "version": "0.1.0-1", "artifacts": map[string]any{},
			})
			s := newTestSession(ts.URL)
			b := rootfsTestBuilt(t, image, c.jit)
			res, err := s.shipRootfs(context.Background(), apiAcct{Seg: "acct"}, "shop", "0.1.0-1", b, c.hibernate, "", "")
			if err != nil {
				t.Fatalf("shipRootfs: %v", err)
			}
			if res.NoOp || res.Version != "0.1.0-1" {
				t.Errorf("result %+v", res)
			}
			if len(*parts) != 2 {
				t.Fatalf("%d parts, want meta and the image", len(*parts))
			}
			meta, img := (*parts)[0], (*parts)[1]
			if meta.name != "meta" {
				t.Fatalf("first part %q, want meta", meta.name)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(meta.body, &got); err != nil {
				t.Fatalf("meta %s: %v", meta.body, err)
			}
			if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, c.want) {
				t.Errorf("meta keys %v, want %v (%s)", keys, c.want, meta.body)
			}
			var m struct {
				Version    string                     `json:"version"`
				Kind       string                     `json:"kind"`
				Processes  map[string]release.Process `json:"processes"`
				Hibernate  bool                       `json:"hibernate"`
				JIT        bool                       `json:"jit"`
				RootfsSize int64                      `json:"rootfs_size"`
			}
			if err := json.Unmarshal(meta.body, &m); err != nil {
				t.Fatal(err)
			}
			if m.Version != "0.1.0-1" || m.Kind != "rootfs" || m.RootfsSize != int64(len(image)) ||
				m.Hibernate != c.hibernate || m.JIT != c.jit || !release.ProcessesEqual(m.Processes, b.procs) {
				t.Errorf("meta %s", meta.body)
			}
			if img.name != "rootfs-linux-arm64" || img.file == "" || !bytes.Equal(img.body, image) {
				t.Errorf("image part %q (file %q), %d bytes", img.name, img.file, len(img.body))
			}
		})
	}
}

func TestAPISessionShipRootfsNamesAnOldConsole(t *testing.T) {
	ts, _ := rootfsTestConsole(t, http.StatusBadRequest, map[string]string{"error": `invalid kind (want "binary" or "static")`})
	s := newTestSession(ts.URL)
	_, err := s.shipRootfs(context.Background(), apiAcct{Seg: "acct"}, "shop", "0.1.0-1", rootfsTestBuilt(t, []byte("image"), false), false, "", "")
	if want := "this console does not take rootfs releases yet. update the console, then ship again"; err == nil || err.Error() != want {
		t.Fatalf("shipRootfs: %v, want %q", err, want)
	}

	// Any other refusal is the console's own sentence.
	ts, _ = rootfsTestConsole(t, http.StatusConflict, map[string]string{"error": "shop is a binary app"})
	s = newTestSession(ts.URL)
	_, err = s.shipRootfs(context.Background(), apiAcct{Seg: "acct"}, "shop", "0.1.0-1", rootfsTestBuilt(t, []byte("image"), false), false, "", "")
	if err == nil || err.Error() != "shop is a binary app" {
		t.Fatalf("shipRootfs: %v, want the console's refusal", err)
	}
}

// TestAPISessionShipRootfsCarriesAssets: ship --rootfs sends its --assets
// folders in the meta part the way the binary path does, refuses an answer
// that does not echo them (EAC-22, checkAssetsEcho), and sends no assets key
// when none were given.
func TestAPISessionShipRootfsCarriesAssets(t *testing.T) {
	image := []byte("squashfs image bytes")
	answer := map[string]any{"result": "shipped", "version": "0.1.0-1", "artifacts": map[string]any{},
		"assets": map[string]any{"paths": []string{"/img/", "/assets/"}}}
	ship := func(t *testing.T, answer map[string]any, assets []string) ([]rootfsTestPart, error) {
		ts, parts := rootfsTestConsole(t, http.StatusCreated, answer)
		s := newTestSession(ts.URL)
		s.shipAssets = assets
		_, err := s.shipRootfs(context.Background(), apiAcct{Seg: "acct"}, "shop", "0.1.0-1", rootfsTestBuilt(t, image, false), false, "", "")
		return *parts, err
	}
	metaAssets := func(t *testing.T, parts []rootfsTestPart) *release.Assets {
		t.Helper()
		if len(parts) == 0 || parts[0].name != "meta" {
			t.Fatalf("parts %+v, want meta first", parts)
		}
		var m struct {
			Assets *release.Assets `json:"assets"`
		}
		if err := json.Unmarshal(parts[0].body, &m); err != nil {
			t.Fatal(err)
		}
		return m.Assets
	}

	parts, err := ship(t, answer, []string{"/assets/", "/img/"})
	if err != nil {
		t.Fatalf("shipRootfs with an echo: %v", err)
	}
	if got := metaAssets(t, parts); got == nil || !slices.Equal(got.Paths, []string{"/assets/", "/img/"}) {
		t.Fatalf("meta assets %+v, want [/assets/ /img/] in the order given", got)
	}

	noEcho := maps.Clone(answer)
	delete(noEcho, "assets")
	if _, err := ship(t, noEcho, []string{"/assets/", "/img/"}); err == nil || err.Error() != eac22Text {
		t.Fatalf("an answer without the echo: %v, want EAC-22", err)
	}

	parts, err = ship(t, noEcho, nil)
	if err != nil {
		t.Fatalf("a ship with no folders needs no echo: %v", err)
	}
	if got := metaAssets(t, parts); got != nil || bytes.Contains(parts[0].body, []byte("assets")) {
		t.Fatalf("a ship with no folders sent %s", parts[0].body)
	}
}
