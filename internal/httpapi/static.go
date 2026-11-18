package httpapi

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
)

// CacheHeader is the Cache-Control of cached static paths (31 days).
const CacheHeader = "public, max-age=2678400"

// DirFS returns dir as a file system that cannot be escaped, not even
// through symlinks (aiohttp serves with follow_symlinks=False).
func DirFS(dir string) (fs.FS, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return root.FS(), nil
}

// RegisterStaticDir serves the files of fsys under urlPath
// (StaticPathConfig on a directory).
func (s *Server) RegisterStaticDir(urlPath string, fsys fs.FS, cache bool) error {
	prefix := strings.TrimSuffix(urlPath, "/")
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveFile(w, r, fsys, r.PathValue("filename"), cache)
	})
	return s.handle(http.MethodGet, prefix+"/{filename...}", corsConfigured, h)
}

// RegisterStaticFile serves one file of fsys at urlPath (StaticPathConfig
// on a file).
func (s *Server) RegisterStaticFile(urlPath string, fsys fs.FS, name string, cache bool) error {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveFile(w, r, fsys, name, cache)
	})
	return s.handle(http.MethodGet, urlPath, corsConfigured, h)
}

// contentType guesses from the extension, as mimetypes does.
func contentType(name string) string {
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

// serveFile serves name from fsys, preferring a precompressed .br or .gz
// sibling the client accepts. Directories are 403, missing files 404.
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, cache bool) {
	name = strings.TrimPrefix(name, "/")
	if name == "" {
		name = "."
	}
	if !fs.ValidPath(name) {
		WriteError(w, http.StatusNotFound)
		return
	}
	st, err := fs.Stat(fsys, name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		WriteError(w, http.StatusNotFound)
		return
	case err != nil:
		WriteError(w, http.StatusForbidden)
		return
	case st.IsDir():
		WriteError(w, http.StatusForbidden)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType(name))
	if cache {
		h.Set("Cache-Control", CacheHeader)
	}
	serve, mod := name, st.ModTime()
	compressed := false
	for _, enc := range []struct{ name, ext string }{{"br", ".br"}, {"gzip", ".gz"}} {
		cst, err := fs.Stat(fsys, name+enc.ext)
		if err != nil || cst.IsDir() {
			continue
		}
		compressed = true
		if acceptsEncoding(r, enc.name) {
			serve, mod = name+enc.ext, cst.ModTime()
			h.Set("Content-Encoding", enc.name)
			break
		}
	}
	if compressed {
		h.Add("Vary", "Accept-Encoding")
	}
	f, err := fsys.Open(serve)
	if err != nil {
		WriteError(w, http.StatusNotFound)
		return
	}
	defer func() { _ = f.Close() }()
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		b, err := io.ReadAll(f)
		if err != nil {
			WriteError(w, http.StatusInternalServerError)
			return
		}
		rs = bytes.NewReader(b)
	}
	http.ServeContent(w, r, "", mod, rs)
}
