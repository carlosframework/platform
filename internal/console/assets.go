package console

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strconv"
)

// The console's own static files: the Fiesta 2.1.0 release files the operator
// shell links (copied unmodified, see static/fiesta/2.1.0/VERSION), the older
// Rastrillo copies (static/rastrillo/VERSION), ops.css, demo_claim.js and the
// Carloku theme's face and mark (static/carloku, copied from carloku.com).
// They are embedded in the binary and served at /static/{hash}/{file...},
// where {hash} is the first twelve hex digits of the file's SHA-256. A changed
// file has a new URL, so a browser may keep an old URL for a year.
//
//go:embed static
var staticFS embed.FS

// assetFile is one embedded file, read once at start-up.
type assetFile struct {
	Body       []byte
	Hash, Type string
}

// assets maps a path under static/ ("fiesta/2.1.0/core.css", "ops.css") to its
// file. It is the whole set handleStatic can serve: the request path is only
// ever a key into this map and never reaches a filesystem call.
var assets = loadAssets()

func loadAssets() map[string]assetFile {
	out := map[string]assetFile{}
	err := fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := staticFS.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		name := p[len("static/"):]
		out[name] = assetFile{Body: body, Hash: hex.EncodeToString(sum[:])[:12], Type: assetType(name)}
		return nil
	})
	if err != nil {
		panic("console: reading the embedded static files: " + err.Error())
	}
	return out
}

func assetType(name string) string {
	switch path.Ext(name) {
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".woff2":
		return "font/woff2"
	}
	return "text/plain; charset=utf-8"
}

// assetURL is the URL of an embedded file, with its hash in the path. A name
// that is not embedded panics, so a template that asks for one fails its
// render and a test sees it.
func assetURL(name string) string {
	a, ok := assets[name]
	if !ok {
		panic("console: unknown asset " + name)
	}
	return "/static/" + a.Hash + "/" + name
}

// handleStatic serves one embedded file. It is public and reads nothing. The
// file comes from the assets map only. The hash decides the cache policy: the
// current hash is immutable, any other (a page rendered before a deploy) still
// gets the current bytes but must be revalidated.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	a, ok := assets[r.PathValue("file")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.Type)
	h.Set("X-Content-Type-Options", "nosniff")
	if r.PathValue("hash") == a.Hash {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	h.Set("Content-Length", strconv.Itoa(len(a.Body)))
	w.Write(a.Body)
}
