package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

// guiHandler serves the console with validators (V0.6). Embedded files have
// no modification time, so without an ETag the browser downloaded every
// file on every load. Each file's ETag is its content hash; "no-cache" makes
// the browser revalidate and get a 304 when nothing changed, so a new hub
// version is still picked up on the next load. Hashes are remembered for the
// embedded console; files served from disk (-gui-dir) are rehashed per
// request because they change while the hub runs.
func guiHandler(fsys fs.FS, fromDisk bool) http.Handler {
	files := http.FileServerFS(fsys)
	var etags sync.Map // file name -> quoted etag
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		tag, ok := etags.Load(name)
		if !ok {
			if b, err := fs.ReadFile(fsys, name); err == nil {
				sum := sha256.Sum256(b)
				tag = `"` + hex.EncodeToString(sum[:12]) + `"`
				if !fromDisk {
					etags.Store(name, tag)
				}
			}
		}
		if t, ok := tag.(string); ok {
			w.Header().Set("ETag", t)
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}
