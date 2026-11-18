// Command fetchfrontend downloads the pinned home-assistant-frontend wheel,
// checks its hash and unpacks the build into internal/frontend/dist for
// embedding.
//
// Only what a modern browser loads is kept: frontend_es5 (legacy browsers,
// a non-goal), source maps and the .br variants are dropped, and a file
// with a .gz sibling is stored only as .gz (the server gunzips it for the
// rare client without gzip). That turns ~173 MB into ~25 MB.
//
//	go run ./tools/fetchfrontend [-wheel file.whl] [-out internal/frontend/dist]
package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gonzalop/hago/internal/frontend"
)

// The wheel of frontend.Version and its sha256 from PyPI.
const (
	wheelURL    = "https://files.pythonhosted.org/packages/c2/85/b17f6763dc60a7f2191f6a2b1c58c6ba3f93b698368cfe64bf288c48eeea/home_assistant_frontend-20261028.6-py3-none-any.whl"
	wheelSHA256 = "8b113579212f36ef74e76cd998e5690422d108f486c7ea4395fe2f5aa21206ac"
)

func main() {
	wheel := flag.String("wheel", "", "use this wheel instead of downloading (still hash-checked)")
	out := flag.String("out", "internal/frontend/dist", "output directory")
	flag.Parse()
	if err := run(*wheel, *out); err != nil {
		fmt.Fprintln(os.Stderr, "fetchfrontend:", err)
		os.Exit(1)
	}
}

func run(wheel, out string) error {
	if !strings.Contains(wheelURL, frontend.Version) {
		return fmt.Errorf("wheelURL is not for frontend.Version %s", frontend.Version)
	}
	if wheel == "" {
		var err error
		if wheel, err = download(); err != nil {
			return err
		}
	}
	if err := checkHash(wheel); err != nil {
		return err
	}
	zr, err := zip.OpenReader(wheel)
	if err != nil {
		return err
	}
	defer zr.Close()
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		if name, ok := strings.CutPrefix(f.Name, "hass_frontend/"); ok && !strings.HasSuffix(name, "/") {
			files[name] = f
		}
	}
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	n, size := 0, int64(0)
	for name, f := range files {
		if !keep(name) {
			continue
		}
		src := f
		if gz, ok := files[name+".gz"]; ok {
			src, name = gz, name+".gz"
		}
		w, err := write(filepath.Join(out, filepath.FromSlash(name)), src)
		if err != nil {
			return err
		}
		n, size = n+1, size+w
	}
	// Keeps the directory in git (see .gitignore) for an embed without a
	// fetched frontend.
	if err := os.WriteFile(filepath.Join(out, ".gitkeep"), nil, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %d files, %.1f MB, to %s\n", n, float64(size)/(1<<20), out)
	return nil
}

// keep reports whether a raw (uncompressed) file of the build is served.
func keep(name string) bool {
	switch {
	case strings.HasPrefix(name, "frontend_es5/"), strings.HasPrefix(name, "__pycache__/"):
		return false
	case strings.HasSuffix(name, ".map"), strings.HasSuffix(name, ".br"), strings.HasSuffix(name, ".gz"),
		strings.HasSuffix(name, ".py"), name == "py.typed":
		return false
	}
	return true
}

func write(path string, f *zip.File) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	r, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	w, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(w, r)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// download fetches the wheel into the user cache directory, once.
func download() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "hago", filepath.Base(wheelURL))
	if checkHash(path) == nil {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	fmt.Println("downloading", wheelURL)
	resp, err := http.Get(wheelURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download: %s", resp.Status)
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return path, os.Rename(tmp, path)
}

func checkHash(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wheelSHA256 {
		return errors.New(path + ": sha256 " + got + ", want " + wheelSHA256)
	}
	return nil
}
