package frontend

import (
	"compress/gzip"
	"embed"
	"errors"
	"io"
	"io/fs"
	"strings"
	"time"
)

// Version is the pinned home-assistant-frontend release (the frontend
// manifest's requirement at the pinned Home Assistant version).
const Version = "20261028.6"

//go:embed all:dist
var dist embed.FS

// Embedded returns the build embedded by tools/fetchfrontend, nil when
// it was not fetched.
func Embedded() fs.FS {
	sub, _ := fs.Sub(dist, "dist")
	if _, err := fs.Stat(sub, "index.html.gz"); err != nil {
		if _, err := fs.Stat(sub, "index.html"); err != nil {
			return nil
		}
	}
	return gzFS{sub}
}

// gzFS shows a file stored only as name.gz also under name, decompressed,
// so static serving finds the plain file and its .gz sibling.
type gzFS struct{ fsys fs.FS }

func (g gzFS) Open(name string) (fs.File, error) {
	f, err := g.fsys.Open(name)
	if err == nil || !errors.Is(err, fs.ErrNotExist) || strings.HasSuffix(name, ".gz") {
		return f, err
	}
	gf, gerr := g.fsys.Open(name + ".gz")
	if gerr != nil {
		return nil, err
	}
	zr, gerr := gzip.NewReader(gf)
	if gerr != nil {
		_ = gf.Close()
		return nil, gerr
	}
	return &gunzipFile{gf, zr}, nil
}

type gunzipFile struct {
	gz fs.File
	zr *gzip.Reader
}

func (f *gunzipFile) Read(b []byte) (int, error) { return f.zr.Read(b) }
func (f *gunzipFile) Close() error               { return f.gz.Close() }

func (f *gunzipFile) Stat() (fs.FileInfo, error) {
	st, err := f.gz.Stat()
	if err != nil {
		return nil, err
	}
	return gunzipInfo{st}, nil
}

// gunzipInfo is the .gz file's info under the plain name; the size is
// unknown.
type gunzipInfo struct{ fs.FileInfo }

func (i gunzipInfo) Name() string       { return strings.TrimSuffix(i.FileInfo.Name(), ".gz") }
func (i gunzipInfo) Size() int64        { return -1 }
func (i gunzipInfo) ModTime() time.Time { return i.FileInfo.ModTime() }

// readFile reads a file of fsys, through gzFS when it is one.
func readFile(fsys fs.FS, name string) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
