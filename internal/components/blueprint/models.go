package blueprint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/awesomeversion"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the blueprint integration domain.
const Domain = "blueprint"

var registries sync.Map // *core.Hass -> *Registry

// Registry holds the registered DomainBlueprints for a Hass instance.
type Registry struct {
	hass      *core.Hass
	haVersion string
	mu        sync.RWMutex
	domains   map[string]*DomainBlueprints
}

// ForHass returns the blueprint Registry for h, creating it on first use.
func ForHass(h *core.Hass) *Registry {
	if v, ok := registries.Load(h); ok {
		return v.(*Registry)
	}
	r := &Registry{
		hass:      h,
		haVersion: compat.HAVersion,
		domains:   map[string]*DomainBlueprints{},
	}
	actual, _ := registries.LoadOrStore(h, r)
	return actual.(*Registry)
}

// SetHAVersion overrides the Home Assistant version used for min_version
// validation (useful for golden tests pinned to a specific release).
func (r *Registry) SetHAVersion(v string) {
	r.mu.Lock()
	r.haVersion = v
	r.mu.Unlock()
}

// HAVersion returns the Home Assistant version used for min_version checks.
func (r *Registry) HAVersion() string {
	r.mu.RLock()
	v := r.haVersion
	r.mu.RUnlock()
	return v
}

// Domain returns the registered DomainBlueprints for domain, or nil.
func (r *Registry) Domain(domain string) *DomainBlueprints {
	r.mu.RLock()
	db := r.domains[domain]
	r.mu.RUnlock()
	return db
}

// Register registers db under db.Domain.
func (r *Registry) Register(db *DomainBlueprints) {
	r.mu.Lock()
	r.domains[db.domain] = db
	r.mu.Unlock()
}

// SpecOptions configure NewBlueprint.
type SpecOptions struct {
	Path           string
	ExpectedDomain string
	Schema         schema.Validator // defaults to BlueprintSchema when nil
}

// Blueprint is Blueprint in blueprint/models.py.
type Blueprint struct {
	Domain       string
	Data         *pyval.Dict
	originalData *pyval.Dict
}

// NewBlueprint validates and constructs a Blueprint from parsed YAML data.
func NewBlueprint(data *pyval.Dict, opts SpecOptions) (*Blueprint, error) {
	if opts.Schema == nil {
		opts.Schema = BlueprintSchema
	}
	orig := deepCopyDict(data)
	validatedAny, err := opts.Schema(data)
	if err != nil {
		return nil, newInvalidBlueprint(opts.ExpectedDomain, opts.Path, data, err)
	}
	vd, _ := validatedAny.(*pyval.Dict)
	if vd == nil {
		return nil, newInvalidBlueprint(opts.ExpectedDomain, opts.Path, data, schema.Errorf("expected a mapping"))
	}
	bpMetaRaw, _ := vd.GetStr(ConfBlueprint)
	bpMeta := bpMetaRaw.(*pyval.Dict)
	dataDomainRaw, _ := bpMeta.GetStr("domain")
	dataDomain := pyval.Str(dataDomainRaw)
	bp := &Blueprint{
		Domain:       dataDomain,
		Data:         vd,
		originalData: orig,
	}
	if opts.ExpectedDomain != "" && dataDomain != opts.ExpectedDomain {
		name := opts.Path
		if name == "" {
			name = bp.Name()
		}
		return nil, newInvalidBlueprint(opts.ExpectedDomain, name, vd,
			fmt.Errorf("Found incorrect blueprint type %s, expected %s", dataDomain, opts.ExpectedDomain))
	}

	inputs := bp.Inputs()
	var missing []string
	for name := range hayaml.ExtractInputs(vd) {
		if _, ok := inputs.GetStr(name); !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		name := opts.Path
		if name == "" {
			name = bp.Name()
		}
		return nil, newInvalidBlueprint(dataDomain, name, vd,
			fmt.Errorf("Missing input definition for %s", strings.Join(missing, ", ")))
	}
	return bp, nil
}

// Name returns the blueprint's name.
func (bp *Blueprint) Name() string {
	v, _ := bp.Metadata().GetStr("name")
	return pyval.Str(v)
}

// Metadata returns the blueprint metadata mapping (data["blueprint"]).
func (bp *Blueprint) Metadata() *pyval.Dict {
	v, _ := bp.Data.GetStr(ConfBlueprint)
	d, _ := v.(*pyval.Dict)
	return d
}

// Inputs returns the flattened blueprint inputs mapping (input name -> schema dict or nil).
func (bp *Blueprint) Inputs() *pyval.Dict {
	out := pyval.NewDict()
	rawInputs, _ := bp.Metadata().GetStr(ConfInput)
	inputs, _ := rawInputs.(*pyval.Dict)
	if inputs == nil {
		return out
	}
	for i := range inputs.Len() {
		k, val := inputs.At(i)
		if d, ok := val.(*pyval.Dict); ok {
			if subRaw, hasSub := d.GetStr(ConfInput); hasSub {
				if sub, ok := subRaw.(*pyval.Dict); ok {
					for j := range sub.Len() {
						sk, sval := sub.At(j)
						_ = out.Set(pyval.Str(sk), sval)
					}
					continue
				}
			}
		}
		_ = out.Set(pyval.Str(k), val)
	}
	return out
}

// InputVisibility returns each input's combined visible condition in definition order.
func (bp *Blueprint) InputVisibility() []FieldVisibility {
	var out []FieldVisibility
	rawInputs, _ := bp.Metadata().GetStr(ConfInput)
	inputs, _ := rawInputs.(*pyval.Dict)
	if inputs == nil {
		return out
	}
	for i := range inputs.Len() {
		k, val := inputs.At(i)
		if d, ok := val.(*pyval.Dict); ok {
			if subRaw, hasSub := d.GetStr(ConfInput); hasSub {
				if sub, ok := subRaw.(*pyval.Dict); ok {
					secVis, _ := d.GetStr(ConfVisible)
					for j := range sub.Len() {
						sk, sval := sub.At(j)
						var inpVis any
						if sd, ok := sval.(*pyval.Dict); ok {
							inpVis, _ = sd.GetStr(ConfVisible)
						}
						out = append(out, FieldVisibility{
							Name:    pyval.Str(sk),
							Visible: CombineVisible(secVis, inpVis),
						})
					}
					continue
				}
			}
			inpVis, _ := d.GetStr(ConfVisible)
			out = append(out, FieldVisibility{
				Name:    pyval.Str(k),
				Visible: CombineVisible(inpVis),
			})
			continue
		}
		out = append(out, FieldVisibility{
			Name:    pyval.Str(k),
			Visible: CombineVisible(nil),
		})
	}
	return out
}

// UpdateMetadata updates optional metadata fields on both validated and original data.
func (bp *Blueprint) UpdateMetadata(sourceURL *string) {
	if sourceURL != nil {
		_ = bp.Metadata().Set(ConfSourceURL, *sourceURL)
		if bp.originalData != nil {
			if m, ok := bp.originalData.GetStr(ConfBlueprint); ok {
				if md, ok := m.(*pyval.Dict); ok {
					_ = md.Set(ConfSourceURL, *sourceURL)
				}
			}
		}
	}
}

// YAML dumps the blueprint's original data as YAML.
func (bp *Blueprint) YAML() (string, error) {
	src := bp.originalData
	if src == nil {
		src = bp.Data
	}
	b, err := hayaml.Dump(hayaml.FromPy(src))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Validate checks whether currentHAVersion satisfies homeassistant.min_version.
func (bp *Blueprint) Validate(currentHAVersion string) []string {
	haRaw, ok := bp.Metadata().GetStr(ConfHomeAssistant)
	if !ok {
		return nil
	}
	ha, ok := haRaw.(*pyval.Dict)
	if !ok {
		return nil
	}
	minRaw, ok := ha.GetStr(ConfMinVersion)
	if !ok || minRaw == nil {
		return nil
	}
	minVer := pyval.Str(minRaw)
	if less, err := awesomeversion.New(currentHAVersion).Less(awesomeversion.New(minVer)); err == nil && less {
		return []string{"Requires at least Home Assistant " + minVer}
	}
	return nil
}

// Inputs is BlueprintInputs in blueprint/models.py.
type Inputs struct {
	Blueprint        *Blueprint
	ConfigWithInputs *pyval.Dict
}

// NewInputs creates an Inputs binding bp to configWithInputs.
func NewInputs(bp *Blueprint, configWithInputs *pyval.Dict) *Inputs {
	return &Inputs{
		Blueprint:        bp,
		ConfigWithInputs: configWithInputs,
	}
}

// Inputs returns configWithInputs["use_blueprint"]["input"].
func (bi *Inputs) Inputs() *pyval.Dict {
	ubRaw, _ := bi.ConfigWithInputs.GetStr(ConfUseBlueprint)
	ub, _ := ubRaw.(*pyval.Dict)
	if ub == nil {
		return pyval.NewDict()
	}
	inRaw, _ := ub.GetStr(ConfInput)
	in, _ := inRaw.(*pyval.Dict)
	if in == nil {
		return pyval.NewDict()
	}
	return in
}

// InputsWithDefault fills missing inputs with configured defaults and clears
// hidden fields to their defaults (or nil).
func (bi *Inputs) InputsWithDefault() *pyval.Dict {
	inputs := bi.Inputs()
	bpInputs := bi.Blueprint.Inputs()
	out := inputs.Copy()

	for i := range bpInputs.Len() {
		k, bpInp := bpInputs.At(i)
		name := pyval.Str(k)
		if _, ok := inputs.GetStr(name); ok {
			continue
		}
		if d, ok := bpInp.(*pyval.Dict); ok {
			if def, hasDef := d.GetStr("default"); hasDef {
				_ = out.Set(name, def)
			}
		}
	}

	hidden := GetHiddenFields(bi.Blueprint.InputVisibility(), out)
	for i := range bpInputs.Len() {
		k, bpInp := bpInputs.At(i)
		name := pyval.Str(k)
		if !hidden[name] {
			continue
		}
		var def any
		if d, ok := bpInp.(*pyval.Dict); ok {
			def, _ = d.GetStr("default")
		}
		_ = out.Set(name, def)
	}
	return out
}

// Validate checks that every defined blueprint input has a value or default.
func (bi *Inputs) Validate() error {
	withDef := bi.InputsWithDefault()
	bpInputs := bi.Blueprint.Inputs()
	var missing []string
	for i := range bpInputs.Len() {
		k, _ := bpInputs.At(i)
		name := pyval.Str(k)
		if _, ok := withDef.GetStr(name); !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return newMissingInput(bi.Blueprint.Domain, bi.Blueprint.Name(), missing)
	}
	return nil
}

// Substitute replaces !input references in Blueprint.Data and merges with
// ConfigWithInputs, stripping use_blueprint and blueprint.
func (bi *Inputs) Substitute() (*pyval.Dict, error) {
	processedAny, err := hayaml.Substitute(bi.Blueprint.Data, bi.InputsWithDefault())
	if err != nil {
		return nil, err
	}
	processed, _ := processedAny.(*pyval.Dict)
	combined := pyval.NewDict()
	if processed != nil {
		for i := range processed.Len() {
			k, v := processed.At(i)
			_ = combined.Set(k, v)
		}
	}
	if bi.ConfigWithInputs != nil {
		for i := range bi.ConfigWithInputs.Len() {
			k, v := bi.ConfigWithInputs.At(i)
			_ = combined.Set(k, v)
		}
	}
	combined.Delete(ConfUseBlueprint)
	combined.Delete(ConfBlueprint)
	return combined, nil
}

// DomainBlueprintsOptions configure NewDomainBlueprints.
type DomainBlueprintsOptions struct {
	Hass            *core.Hass
	ConfigDir       string // optional override when Hass is nil (e.g. check_config)
	Domain          string
	Logger          *slog.Logger
	InUse           func(path string) bool
	ReloadConsumers func(ctx context.Context, path string) error
	Schema          schema.Validator
	Register        bool // registers into ForHass(Hass) when Hass != nil
}

// DomainBlueprints is DomainBlueprints in blueprint/models.py.
type DomainBlueprints struct {
	hass            *core.Hass
	configDir       string
	domain          string
	logger          *slog.Logger
	inUse           func(path string) bool
	reloadConsumers func(ctx context.Context, path string) error
	schema          schema.Validator

	loadMu sync.Mutex
	mu     sync.Mutex
	cache  map[string]*Blueprint // nil value means cached FailedToLoad/removed
}

// NewDomainBlueprints creates a DomainBlueprints instance and optionally
// registers it on Hass's blueprint registry.
func NewDomainBlueprints(o DomainBlueprintsOptions) *DomainBlueprints {
	dir := o.ConfigDir
	if dir == "" && o.Hass != nil {
		dir = o.Hass.ConfigDir
	}
	sch := o.Schema
	if sch == nil {
		sch = BlueprintSchema
	}
	db := &DomainBlueprints{
		hass:            o.Hass,
		configDir:       dir,
		domain:          o.Domain,
		logger:          o.Logger,
		inUse:           o.InUse,
		reloadConsumers: o.ReloadConsumers,
		schema:          sch,
		cache:           map[string]*Blueprint{},
	}
	if o.Register && o.Hass != nil {
		ForHass(o.Hass).Register(db)
	}
	return db
}

// BlueprintFolder returns <configDir>/blueprints/<domain>.
func (db *DomainBlueprints) BlueprintFolder() string {
	return filepath.Join(db.configDir, BlueprintFolder, db.domain)
}

// ResetCache clears the loaded blueprint cache.
func (db *DomainBlueprints) ResetCache() {
	db.loadMu.Lock()
	defer db.loadMu.Unlock()
	db.mu.Lock()
	db.cache = map[string]*Blueprint{}
	db.mu.Unlock()
}

func (db *DomainBlueprints) loadBlueprint(bpPath string) (*Blueprint, error) {
	if db.configDir == "" {
		return nil, newFailedToLoad(db.domain, bpPath, fmt.Errorf("Unable to find %s", bpPath))
	}
	fullPath := filepath.Join(db.BlueprintFolder(), filepath.FromSlash(bpPath))
	data, err := loadYAMLDict(fullPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, newFailedToLoad(db.domain, bpPath, fmt.Errorf("Unable to find %s", bpPath))
		}
		return nil, newFailedToLoad(db.domain, bpPath, err)
	}
	return NewBlueprint(data, SpecOptions{
		Path:           bpPath,
		ExpectedDomain: db.domain,
		Schema:         db.schema,
	})
}

// Entry is a loaded blueprint or the error encountered loading it.
type Entry struct {
	Blueprint *Blueprint
	Err       error
}

// GetBlueprints loads and returns all *.yaml blueprints under BlueprintFolder.
func (db *DomainBlueprints) GetBlueprints() map[string]Entry {
	if db.configDir == "" {
		return map[string]Entry{}
	}
	db.loadMu.Lock()
	defer db.loadMu.Unlock()
	folder := db.BlueprintFolder()
	results := map[string]Entry{}
	_ = filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".yaml") {
			return nil
		}
		rel, err := filepath.Rel(folder, p)
		if err != nil {
			return nil
		}
		bpPath := filepath.ToSlash(rel)

		db.mu.Lock()
		cached := db.cache[bpPath]
		db.mu.Unlock()

		if cached == nil {
			bp, err := db.loadBlueprint(bpPath)
			if err != nil {
				if _, ok := errors.AsType[*Error](err); ok {
					db.mu.Lock()
					db.cache[bpPath] = nil
					db.mu.Unlock()
					results[bpPath] = Entry{Err: err}
					return nil
				}
				return err
			}
			db.mu.Lock()
			db.cache[bpPath] = bp
			db.mu.Unlock()
			cached = bp
		}
		results[bpPath] = Entry{Blueprint: cached}
		return nil
	})
	return results
}

// GetBlueprint returns the blueprint at bpPath, caching successful loads and FailedToLoad.
func (db *DomainBlueprints) GetBlueprint(bpPath string) (*Blueprint, error) {
	db.mu.Lock()
	if bp, ok := db.cache[bpPath]; ok {
		db.mu.Unlock()
		if bp == nil {
			return nil, newFailedToLoad(db.domain, bpPath, fmt.Errorf("Unable to find %s", bpPath))
		}
		return bp, nil
	}
	db.mu.Unlock()

	db.loadMu.Lock()
	defer db.loadMu.Unlock()

	db.mu.Lock()
	if bp, ok := db.cache[bpPath]; ok {
		db.mu.Unlock()
		if bp == nil {
			return nil, newFailedToLoad(db.domain, bpPath, fmt.Errorf("Unable to find %s", bpPath))
		}
		return bp, nil
	}
	db.mu.Unlock()

	bp, err := db.loadBlueprint(bpPath)
	if err != nil {
		if IsKind(err, ErrFailedToLoad) {
			db.mu.Lock()
			db.cache[bpPath] = nil
			db.mu.Unlock()
		}
		return nil, err
	}
	db.mu.Lock()
	db.cache[bpPath] = bp
	db.mu.Unlock()
	return bp, nil
}

// InputsFromConfig validates a use_blueprint instance config, loads its
// blueprint and validates inputs.
func (db *DomainBlueprints) InputsFromConfig(configWithBlueprint *pyval.Dict) (*Inputs, error) {
	validatedAny, err := BlueprintInstanceFields(configWithBlueprint)
	if err != nil {
		return nil, newInvalidBlueprintInputs(db.domain, configWithBlueprint, err)
	}
	validated := validatedAny.(*pyval.Dict)
	ubRaw, _ := validated.GetStr(ConfUseBlueprint)
	ub := ubRaw.(*pyval.Dict)
	pathRaw, _ := ub.GetStr("path")
	bpPath := pyval.Str(pathRaw)

	bp, err := db.GetBlueprint(bpPath)
	if err != nil {
		return nil, err
	}
	inputs := NewInputs(bp, validated)
	if err := inputs.Validate(); err != nil {
		return nil, err
	}
	return inputs, nil
}

// RemoveBlueprint removes bpPath from disk if not in use.
func (db *DomainBlueprints) RemoveBlueprint(bpPath string) error {
	if db.inUse != nil && db.inUse(bpPath) {
		return newBlueprintInUse(db.domain, bpPath)
	}
	db.loadMu.Lock()
	defer db.loadMu.Unlock()
	fullPath := filepath.Join(db.BlueprintFolder(), filepath.FromSlash(bpPath))
	if err := os.Remove(fullPath); err != nil {
		return err
	}
	db.mu.Lock()
	db.cache[bpPath] = nil
	db.mu.Unlock()
	return nil
}

// AddBlueprint saves bp to bpPath on disk, optionally overriding an existing file.
func (db *DomainBlueprints) AddBlueprint(ctx context.Context, bp *Blueprint, bpPath string, allowOverride bool) (bool, error) {
	content, err := bp.YAML()
	if err != nil {
		return false, err
	}
	db.loadMu.Lock()
	fullPath := filepath.Join(db.BlueprintFolder(), filepath.FromSlash(bpPath))
	_, statErr := os.Stat(fullPath)
	exists := statErr == nil
	if !allowOverride && exists {
		db.loadMu.Unlock()
		return false, newFileAlreadyExists(db.domain, bpPath)
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		db.loadMu.Unlock()
		return false, err
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
		db.loadMu.Unlock()
		return false, err
	}
	db.mu.Lock()
	db.cache[bpPath] = bp
	db.mu.Unlock()
	db.loadMu.Unlock()
	if exists && db.reloadConsumers != nil {
		if err := db.reloadConsumers(ctx, bpPath); err != nil {
			return exists, err
		}
	}
	return exists, nil
}

// Populate copies the domain's built-in blueprints into
// blueprints/<domain>/homeassistant if the cache is empty and the folder does
// not exist yet.
func (db *DomainBlueprints) Populate() error {
	if db.configDir == "" {
		return nil
	}
	db.mu.Lock()
	cached := len(db.cache) > 0
	db.mu.Unlock()
	if cached {
		return nil
	}
	folder := db.BlueprintFolder()
	if _, err := os.Stat(folder); err == nil {
		return nil
	}
	files := metadata.Blueprints(db.domain)
	if len(files) == 0 {
		return nil
	}
	dst := filepath.Join(folder, "homeassistant")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dst, name), files[name], 0o644); err != nil {
			return err
		}
	}
	return nil
}

func loadYAMLDict(path string) (*pyval.Dict, error) {
	v, err := (&hayaml.Loader{}).LoadFile(path)
	if err != nil {
		return nil, err
	}
	if v.Kind == hayaml.Null {
		return pyval.NewDict(), nil
	}
	if v.Kind != hayaml.Map {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("YAML file %s does not contain a mapping", path)}
	}
	py, err := hayaml.ToPy(v, nil)
	if err != nil {
		return nil, err
	}
	return py.(*pyval.Dict), nil
}

func parseYAMLDict(raw string) (*pyval.Dict, error) {
	v, err := (&hayaml.Loader{}).Parse("<yaml>", []byte(raw))
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	py, err := hayaml.ToPy(v, nil)
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	d, ok := py.(*pyval.Dict)
	if !ok {
		return nil, &core.HomeAssistantError{Msg: "Expected YAML to contain a dictionary"}
	}
	return d, nil
}

func deepCopyDict(d *pyval.Dict) *pyval.Dict {
	if d == nil {
		return nil
	}
	v, _ := deepCopyPy(d).(*pyval.Dict)
	return v
}

func deepCopyPy(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		if x == nil {
			return nil
		}
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(deepCopyPy(k), deepCopyPy(val))
		}
		return out
	case *pyval.List:
		if x == nil {
			return nil
		}
		out := pyval.NewList()
		out.Items = make([]any, len(x.Items))
		for i, item := range x.Items {
			out.Items[i] = deepCopyPy(item)
		}
		return out
	}
	return v
}
