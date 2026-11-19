package template

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// MaxCustomTemplateSize is MAX_CUSTOM_TEMPLATE_SIZE.
const MaxCustomTemplateSize = 5 * 1024 * 1024

// CustomTemplates is HassLoader: the jinja files under
// <config>/custom_templates, held in memory for {% import %} and
// {% include %}. It is safe for concurrent use.
type CustomTemplates struct {
	mu      sync.RWMutex
	sources map[string]string
}

// Get is a Loader.
func (c *CustomTemplates) Get(name string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	src, ok := c.sources[name]
	return src, ok
}

// Set replaces the sources (the HassLoader.sources setter).
func (c *CustomTemplates) Set(sources map[string]string) {
	c.mu.Lock()
	c.sources = sources
	c.mu.Unlock()
}

// Load is async_load_custom_templates: every *.jinja file of at most
// MaxCustomTemplateSize under configDir/custom_templates, keyed by its
// path relative to that folder. On error the sources are left as they were.
func (c *CustomTemplates) Load(configDir string) error {
	root := filepath.Join(configDir, "custom_templates")
	sources := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root && os.IsNotExist(err) {
				return fs.SkipAll
			}
			return err
		}
		if !strings.HasSuffix(d.Name(), ".jinja") {
			return nil
		}
		fi, err := os.Stat(path) // is_file() follows symlinks
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > MaxCustomTemplateSize {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !utf8.Valid(data) {
			return fmt.Errorf("%s: invalid UTF-8", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sources[rel] = string(data)
		return nil
	})
	if err != nil {
		return err
	}
	c.Set(sources)
	return nil
}
