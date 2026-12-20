//go:build linux

package edge

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/imagehelper/imagehelpertest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Acceptance with the real helper (edge image resize plan 2, Task 7): plan
// 1's two edges over TLS and the backhaul, with the program
// CARLOS_IMAGE_HELPER names behind each one's socket as systemd serves it,
// one process a connection, and plan 1's admission in front. The app serves
// the helper's corpus under /assets/. Linux only, as the helper is; skipped
// where no helper is named.

// helperE2EFiles are the corpus files the app serves.
var helperE2EFiles = []string{"metadata.jpg", "orient-6.jpg", "animated.gif", "animated.webp",
	"claims-65535.jpg", "side-20000.png", "42-megapixels.png", "truncated-scan.jpg",
	"dc-refinement-lost.jpg", "arithmetic-cut-short.jpg", "dc-sent-twice.jpg", "ac-sent-twice.jpg"}

type helperE2E struct {
	*imgAccept
	home, far *imagehelpertest.Socket
}

func newHelperE2E(t *testing.T) *helperE2E {
	t.Helper()
	imagehelpertest.Path(t) // skip before building anything
	files := map[string][]byte{}
	for _, name := range helperE2EFiles {
		files["/assets/"+name] = imagehelpertest.Corpus(t, name)
	}
	types := map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp", ".gif": "image/gif"}
	x := &helperE2E{imgAccept: &imgAccept{imageE2E: &imageE2E{}, k1: imgNewKey(t)}}
	x.assetE2E = newAssetE2E(t, assetE2EOpts{
		handler: func(w http.ResponseWriter, r *http.Request) {
			body, ok := files[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Content-Type", types[filepath.Ext(r.URL.Path)])
			_, _ = w.Write(body)
		},
		route: func(rt *registry.Route) {
			rt.ImageKeys = provision.EncodeImageKeys([]provision.ImageKey{imgEntry(x.k1, "1")})
		},
	})
	x.policy.sizes = []int{80}
	x.settle(t)
	x.home, x.far = helperE2EArm(t, x.a.edge), helperE2EArm(t, x.b.edge)
	return x
}

// helperE2EArm arms e as the agent does, on the engine the helper names.
func helperE2EArm(t *testing.T, e *Edge) *imagehelpertest.Socket {
	t.Helper()
	s := imagehelpertest.Serve(t, genSockDir(t))
	var pins []imagehelpertest.Pinned
	for _, p := range imagehelper.All() {
		pins = append(pins, imagehelpertest.Pinned{Platform: p.Platform, SHA256: p.SHA256, Engine: p.Engine()})
	}
	imagehelpertest.CheckPinned(t, imagehelpertest.Path(t), s.Engine.Engine, pins)
	e.EnableImageResize(ImageResizeConfig{Helper: s.Path, Slots: 2, Open: (&imgOpener{}).open, Units: s.Units, Engine: s.Engine})
	if e.images.Load() == nil {
		t.Fatalf("the edge did not arm on %+v", s.Engine)
	}
	waitUntil(t, "the starting drain to end", func() bool { return !e.images.Load().admit.isDraining() })
	return s
}

// wantJobs: the home has run n jobs, and the far edge none.
func (x *helperE2E) wantJobs(t *testing.T, n int64) {
	t.Helper()
	if x.home.Jobs() != n || x.far.Jobs() != 0 {
		t.Fatalf("%d jobs at the home and %d at the far edge, want %d and none", x.home.Jobs(), x.far.Jobs(), n)
	}
}

// helperE2EAccepts are P1-9's Accept rows: AVIF, then WebP, then legacy.
var helperE2EAccepts = []string{imgChrome, "image/avif;q=0,image/webp", "image/avif;q=0,image/webp;q=0,image/jpeg"}

// TestHelperE2EGPSNeverReachesAVisitor: where a photo was taken, and all
// else it says about itself, is in no copy either edge serves, in any format.
func TestHelperE2EGPSNeverReachesAVisitor(t *testing.T) {
	x := newHelperE2E(t)
	const path = "/.carlos/img/w=80/assets/metadata.jpg"
	if found := imagehelpertest.Metadata("image/jpeg", imagehelpertest.Corpus(t, "metadata.jpg")); len(found) < 4 {
		t.Fatalf("the check finds only %q in the source", found)
	}
	for _, accept := range helperE2EAccepts {
		for i, be := range []*backhaulEdge{x.b, x.a} {
			resp, body := x.want(t, be, path, 200, imageResized, []string{"", "hit"}[i], "Accept", accept)
			if found := imagehelpertest.Metadata(resp.Header.Get("Content-Type"), []byte(body)); len(found) > 0 {
				t.Errorf("Accept %q: the %s carries %q", accept, resp.Header.Get("Content-Type"), found)
			}
		}
	}
	x.wantJobs(t, int64(len(helperE2EAccepts)))
}

// TestHelperE2EOrientationAndFormats: a portrait phone photo comes out
// upright, at the asked width, in the format the browser's Accept picks,
// through either edge; an explicit format is the same for every browser.
func TestHelperE2EOrientationAndFormats(t *testing.T) {
	x := newHelperE2E(t)
	if !x.home.Engine.AVIF {
		t.Fatal("the helper does not offer AVIF")
	}
	const src = "/assets/orient-6.jpg"
	for _, c := range []struct {
		path, accept, mediaType string
		vary                    bool
	}{
		{"/.carlos/img/w=80" + src, helperE2EAccepts[0], "image/avif", true},
		{"/.carlos/img/w=80" + src, "*/*", "image/avif", true}, // curl, sharing Chrome's copy
		{"/.carlos/img/w=80" + src, helperE2EAccepts[1], "image/webp", true},
		{"/.carlos/img/w=80" + src, helperE2EAccepts[2], "image/jpeg", true},
		{imgSignedURL(x.k1, "w=80,f=webp", src, ""), imgChrome, "image/webp", false},
	} {
		for _, be := range []*backhaulEdge{x.b, x.a} {
			resp, body := x.want(t, be, c.path, 200, imageResized, "", "Accept", c.accept)
			vary := slices.ContainsFunc(strings.Split(strings.Join(resp.Header.Values("Vary"), ","), ","), func(v string) bool {
				return strings.EqualFold(strings.TrimSpace(v), "Accept")
			})
			if got := resp.Header.Get("Content-Type"); got != c.mediaType || vary != c.vary {
				t.Fatalf("%s with Accept %q: %s, Vary %q; want %s, Vary: Accept %v", c.path, c.accept, got, resp.Header.Values("Vary"), c.mediaType, c.vary)
			}
			if w, h := imagehelpertest.Size(t, c.mediaType, []byte(body)); w != 80 || h != 48 {
				t.Errorf("%s with Accept %q: %d by %d, want 80 by 48, upright", c.path, c.accept, w, h)
			}
			if c.mediaType == "image/jpeg" {
				imagehelpertest.WantUpright(t, imagehelpertest.Decode(t, c.mediaType, []byte(body)))
			}
		}
	}
	x.wantJobs(t, 4) // AVIF (curl's too), WebP, JPEG and the explicit WebP
}

// TestHelperE2EPassthroughs: an animated picture is the app's own bytes. A
// GIF takes no job, as the helper takes no GIF; an animated WebP takes one
// a request, which answers passthrough.
func TestHelperE2EPassthroughs(t *testing.T) {
	x := newHelperE2E(t)
	jobs := int64(0)
	for _, c := range []struct {
		name, mediaType string
		job             bool
	}{
		{"animated.gif", "image/gif", false},
		{"animated.webp", "image/webp", true},
	} {
		src := string(imagehelpertest.Corpus(t, c.name))
		for _, be := range []*backhaulEdge{x.b, x.a} {
			resp, body := x.want(t, be, "/.carlos/img/w=80/assets/"+c.name, 200, imagePassthrough, "")
			if body != src || resp.Header.Get("Content-Type") != c.mediaType {
				t.Fatalf("%s: %d bytes of %s, want the app's %d bytes of %s", c.name, len(body), resp.Header.Get("Content-Type"), len(src), c.mediaType)
			}
			if c.job {
				jobs++
			}
			x.wantJobs(t, jobs)
		}
	}
}

// TestHelperE2EBombsAreRefusedNotStored: a picture that claims more pixels
// than the limits allow, or is cut short, is refused at either edge, saying
// why; no one may keep the refusal, and the home keeps nothing of it but
// the app's own source.
func TestHelperE2EBombsAreRefusedNotStored(t *testing.T) {
	helperE2ERefusedNotStored(t, []helperE2ERefusal{
		{"claims-65535.jpg", imageTooLarge},
		{"side-20000.png", imageTooLarge},
		{"42-megapixels.png", imageTooLarge},
		{"truncated-scan.jpg", imageInvalid},
	})
}

// TestHelperE2EDamagedJPEGsAreRefusedNotStored: JPEGs damaged in ways the
// corpus names, each refused as invalid at either edge and
// stored by neither: a DC refinement whose data is gone (libjpeg warns at the
// marker it reaches early), an arithmetic-coded file with a scan cut short
// (refused by its frame before libjpeg, which would zero-fill the scan
// silently), a DC sent a second
// time over a finished picture (libjpeg overwrites it with grey silently) and
// an AC band sent twice. Its own test, as the unsigned bucket
// (imageUnsignedBurst) holds ten jobs an app.
func TestHelperE2EDamagedJPEGsAreRefusedNotStored(t *testing.T) {
	helperE2ERefusedNotStored(t, []helperE2ERefusal{
		{"dc-refinement-lost.jpg", imageInvalid},
		{"arithmetic-cut-short.jpg", imageInvalid},
		{"dc-sent-twice.jpg", imageInvalid},
		{"ac-sent-twice.jpg", imageInvalid},
	})
}

type helperE2ERefusal struct{ name, image string }

// helperE2ERefusedNotStored asks both edges for each case at an unsigned
// size, two jobs a case, and wants each refused as its image says.
func helperE2ERefusedNotStored(t *testing.T, cases []helperE2ERefusal) {
	t.Helper()
	if 2*len(cases) > imageUnsignedBurst {
		t.Fatalf("%d jobs would empty the unsigned bucket", 2*len(cases))
	}
	x := newHelperE2E(t)
	for _, c := range cases {
		for _, be := range []*backhaulEdge{x.b, x.a} {
			x.want(t, be, "/.carlos/img/w=80/assets/"+c.name, 422, c.image, "")
		}
	}
	x.wantJobs(t, int64(2*len(cases))) // nothing stored to answer the second from
	if st := x.aStore.Stats(); st.Entries != len(cases) {
		t.Errorf("the home stored %d entries, want only the %d sources", st.Entries, len(cases))
	}
	if st := x.bStore.Stats(); st.Entries != 0 || st.Reserved != 0 {
		t.Errorf("the far edge stored %+v", st)
	}
}
