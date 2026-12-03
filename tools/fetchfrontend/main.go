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
//	go run ./tools/fetchfrontend -sync [-core scratch/github.com/home-assistant/core] [-version VER]
package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/frontend"
)

// The wheel of frontend.Version and its sha256 from PyPI.
const (
	wheelURL    = "https://files.pythonhosted.org/packages/6c/fc/42fe9c4f334987da8fb93eae1330c01b67c6a82e80ff542426e20b8118eb/home_assistant_frontend-20261125.4-py3-none-any.whl"
	wheelSHA256 = "ba8da715c1a4bb38c269f99c4a715c44806c8c07d1d74a375d5c63456e3d0e28"
)

var pypiBaseURL = "https://pypi.org/pypi"

func main() {
	wheel := flag.String("wheel", "", "use this wheel instead of downloading (still hash-checked)")
	out := flag.String("out", "internal/frontend/dist", "output directory")
	syncFlag := flag.Bool("sync", false, "resolve the frontend wheel from core's frontend/manifest.json + PyPI, update pins, and fetch")
	coreDir := flag.String("core", "scratch/github.com/home-assistant/core", "pinned HA core checkout (used with -sync)")
	version := flag.String("version", "", "explicit home-assistant-frontend version (overrides manifest.json with -sync)")
	flag.Parse()

	ver, url, sha := frontend.Version, wheelURL, wheelSHA256
	if *syncFlag {
		var err error
		ver, url, sha, err = resolvePin(*coreDir, *version)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fetchfrontend:", err)
			os.Exit(1)
		}
	}
	if err := run(*wheel, *out, ver, url, sha); err != nil {
		fmt.Fprintln(os.Stderr, "fetchfrontend:", err)
		os.Exit(1)
	}
	if *syncFlag {
		if err := writePins(ver, url, sha); err != nil {
			fmt.Fprintln(os.Stderr, "fetchfrontend:", err)
			os.Exit(1)
		}
	}
}

func run(wheel, out, ver, url, sha string) error {
	if !strings.Contains(url, ver) {
		return fmt.Errorf("wheelURL is not for frontend.Version %s", ver)
	}
	if wheel == "" {
		var err error
		if wheel, err = download(url, sha); err != nil {
			return err
		}
	}
	if err := checkHash(wheel, sha); err != nil {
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
func download(url, sha string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "hago", filepath.Base(url))
	if checkHash(path, sha) == nil {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	fmt.Println("downloading", url)
	resp, err := http.Get(url)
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

func checkHash(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New(path + ": sha256 " + got + ", want " + want)
	}
	return nil
}

// resolvePin resolves the home-assistant-frontend wheel URL and sha256 from
// PyPI, reading the version from core's frontend/manifest.json when version is
// empty.
func resolvePin(coreDir, version string) (ver, url, sha string, err error) {
	if version == "" {
		version, err = readManifestFrontendVersion(coreDir)
		if err != nil {
			return "", "", "", err
		}
	}
	url, sha, err = lookupPyPIWheel(version)
	if err != nil {
		return "", "", "", err
	}
	return version, url, sha, nil
}

// writePins updates the pinned frontend version, wheel URL, and sha256 in the
// repository source files after the wheel has been verified and unpacked.
func writePins(version, url, sha string) error {
	if err := replaceConst("internal/frontend/assets.go", "Version", version); err != nil {
		return err
	}
	if err := replaceConst("tools/fetchfrontend/main.go", "wheelURL", url); err != nil {
		return err
	}
	if err := replaceConst("tools/fetchfrontend/main.go", "wheelSHA256", sha); err != nil {
		return err
	}
	fmt.Printf("pinned home-assistant-frontend %s (sha256 %s)\n", version, sha[:12])
	return nil
}

func readManifestFrontendVersion(coreDir string) (string, error) {
	p := filepath.Join(coreDir, "homeassistant", "components", "frontend", "manifest.json")
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	var m struct {
		Requirements []string `json:"requirements"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("%s: %w", p, err)
	}
	for _, r := range m.Requirements {
		if v, ok := strings.CutPrefix(r, "home-assistant-frontend=="); ok && v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("%s: no home-assistant-frontend== requirement found", p)
}

func lookupPyPIWheel(version string) (url, sha string, err error) {
	resp, err := http.Get(pypiBaseURL + "/home-assistant-frontend/" + version + "/json")
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("pypi %s: %s", version, resp.Status)
	}
	var body struct {
		URLs []struct {
			Filename string            `json:"filename"`
			URL      string            `json:"url"`
			Digests  map[string]string `json:"digests"`
		} `json:"urls"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", "", err
	}
	for _, u := range body.URLs {
		if strings.HasSuffix(u.Filename, ".whl") {
			if s := u.Digests["sha256"]; len(s) == 64 && u.URL != "" {
				return u.URL, s, nil
			}
		}
	}
	return "", "", fmt.Errorf("pypi %s: no valid wheel found", version)
}

func replaceConst(path, name, value string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`(?m)^((?:const\s+|\t)` + regexp.QuoteMeta(name) + `\s*=\s*)"[^"]*"$`)
	if !re.Match(b) {
		return fmt.Errorf("%s: const %s not found", path, name)
	}
	quoted := strconv.Quote(value)
	out := re.ReplaceAllStringFunc(string(b), func(m string) string {
		prefix := re.FindStringSubmatch(m)[1]
		return prefix + quoted
	})
	return os.WriteFile(path, []byte(out), 0o644)
}
