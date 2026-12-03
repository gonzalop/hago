// Package configedit is components/config/view.py: the REST views the
// frontend's automation and script editors read and save
// automations.yaml and scripts.yaml with.
package configedit

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

// Actions of the post-write hook.
const (
	ActionCreateUpdate = "create_update"
	ActionDelete       = "delete"
)

// View is a BaseEditConfigView.
type View struct {
	// Component and ConfigType make the URL:
	// /api/config/<component>/<config_type>/{config_key}.
	Component, ConfigType string
	// Path is the file, relative to the config dir.
	Path string
	// IDBased: the file is a list of dicts with an id
	// (EditIdBasedConfigView); otherwise a dict by key
	// (EditKeyBasedConfigView).
	IDBased bool
	// StructuredErrors includes an "errors" list in HTTP 400 validation
	// responses (HA's structured_errors).
	StructuredErrors bool
	// KeySchema validates the key.
	KeySchema schema.Validator
	// Validate is data_validator: it may change data in place (HA's
	// validators rename keys of the dict they are given).
	Validate func(key string, data any) error
	// Write is _write_value; nil is the base class's.
	Write func(data any, key string, value any) any
	// Hook is post_write_hook; it runs in the background.
	Hook func(ctx context.Context, action, key string)

	mu sync.Mutex // mutation_lock
}

// Register serves v on srv.
func Register(srv *httpapi.Server, h *core.Hass, v *View) error {
	admin := func(r *http.Request) error {
		if u, _ := httpapi.Info(r).User.(*auth.User); u == nil || !u.IsAdmin() {
			return &core.Unauthorized{}
		}
		return nil
	}
	handle := func(fn func(r *http.Request, key string) (int, any, error)) httpapi.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) error {
			if err := admin(r); err != nil {
				return err
			}
			status, body, err := fn(r, r.PathValue("config_key"))
			if err != nil {
				return err
			}
			return httpapi.JSON(w, r, status, body)
		}
	}
	return srv.RegisterView(&httpapi.View{
		URL: "/api/config/" + v.Component + "/" + v.ConfigType + "/{config_key}", Name: "api:config:" + v.Component + ":" + v.ConfigType,
		Methods: map[string]httpapi.HandlerFunc{
			"GET":    handle(func(_ *http.Request, key string) (int, any, error) { return v.Get(h, key) }),
			"POST":   handle(func(r *http.Request, key string) (int, any, error) { return v.Post(h, key, r.Body) }),
			"DELETE": handle(func(_ *http.Request, key string) (int, any, error) { return v.Delete(h, key) }),
		},
	})
}

// File is the path of the view's file in h's config dir.
func (v *View) File(h *core.Hass) string { return filepath.Join(h.ConfigDir, v.Path) }

// Get is get: the status and body of the response.
func (v *View) Get(h *core.Hass, key string) (int, any, error) {
	v.mu.Lock()
	current, err := v.read(v.File(h))
	v.mu.Unlock()
	if err != nil {
		return 0, nil, err
	}
	value := v.get(current, key)
	if value == nil {
		return http.StatusNotFound, message("Resource not found"), nil
	}
	return http.StatusOK, value, nil
}

func message(msg string) *pyval.Dict { return pyval.DictOf("message", msg) }

// Post is post: the status and body of the response.
func (v *View) Post(h *core.Hass, key string, body io.Reader) (int, any, error) {
	path := v.File(h)
	b, err := io.ReadAll(body)
	if err != nil {
		return 0, nil, err
	}
	data, err := pyval.FromJSON(b)
	if err != nil {
		return http.StatusBadRequest, message("Invalid JSON specified"), nil
	}
	if _, err := v.KeySchema(key); err != nil {
		return http.StatusBadRequest, message("Key malformed: " + err.Error()), nil
	}
	if err := v.Validate(key, data); err != nil {
		var ve *ValidationErrors
		var iv *schema.Invalid
		if errors.As(err, &ve) || errors.As(err, &iv) || isHomeAssistantError(err) {
			res := message("Message malformed: " + err.Error())
			if v.StructuredErrors {
				_ = res.Set("errors", validationErrorsAsDicts(err))
			}
			return http.StatusBadRequest, res, nil
		}
		return 0, nil, err
	}
	v.mu.Lock()
	current, err := v.read(path)
	if err == nil {
		current = v.write(current, key, data)
		err = writeFile(path, current)
	}
	v.mu.Unlock()
	if err != nil {
		return 0, nil, err
	}
	if v.Hook != nil {
		h.Go(context.Background(), func(ctx context.Context) { v.Hook(ctx, ActionCreateUpdate, key) })
	}
	return http.StatusOK, pyval.DictOf("result", "ok"), nil
}

// Delete is delete: the status and body of the response.
func (v *View) Delete(h *core.Hass, key string) (int, any, error) {
	path := v.File(h)
	v.mu.Lock()
	current, err := v.read(path)
	if err != nil {
		v.mu.Unlock()
		return 0, nil, err
	}
	if v.get(current, key) == nil {
		v.mu.Unlock()
		return http.StatusBadRequest, message("Resource not found"), nil
	}
	current = v.delete(current, key)
	err = writeFile(path, current)
	v.mu.Unlock()
	if err != nil {
		return 0, nil, err
	}
	if v.Hook != nil {
		h.Go(context.Background(), func(ctx context.Context) { v.Hook(ctx, ActionDelete, key) })
	}
	return http.StatusOK, pyval.DictOf("result", "ok"), nil
}

// ValidationErrors is a collection of located validation errors returned by
// a View.Validate hook (HA's ValidationErrors).
type ValidationErrors struct {
	Errors []script.ValidationError
}

func (e *ValidationErrors) Error() string {
	if len(e.Errors) == 0 {
		return ""
	}
	return e.Errors[0].String()
}

func validationErrorsAsDicts(err error) *pyval.List {
	var errs []script.ValidationError
	if ve, ok := errors.AsType[*ValidationErrors](err); ok {
		errs = ve.Errors
	} else {
		errs = script.IterValidationErrors(err)
	}
	out := pyval.NewList()
	for _, info := range errs {
		out.Items = append(out.Items, validationErrorAsDict(info))
	}
	return out
}

func validationErrorAsDict(info script.ValidationError) *pyval.Dict {
	d := pyval.NewDict()
	_ = d.Set("message", info.Message())
	_ = d.Set("path", jsonPath(info.Path))
	if iv, ok := info.Err.(*schema.Invalid); ok {
		_ = d.Set("code", nilIfEmpty(iv.Code))
		_ = d.Set("translation_key", nilIfEmpty(iv.TranslationKey))
		_ = d.Set("translation_domain", nil)
		_ = d.Set("translation_placeholders", jsonPlaceholdersAny(iv.Placeholders))
		return d
	}
	var tr *core.Translation
	if te, ok := info.Err.(interface{ Translation() *core.Translation }); ok {
		tr = te.Translation()
	}
	_ = d.Set("code", nil)
	if tr != nil {
		_ = d.Set("translation_key", nilIfEmpty(tr.Key))
		_ = d.Set("translation_domain", nilIfEmpty(tr.Domain))
		_ = d.Set("translation_placeholders", jsonPlaceholdersStr(tr.Placeholders, tr.Order))
	} else {
		_ = d.Set("translation_key", nil)
		_ = d.Set("translation_domain", nil)
		_ = d.Set("translation_placeholders", pyval.NewDict())
	}
	return d
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func jsonPath(path []any) *pyval.List {
	if len(path) > 0 {
		if _, isGroup := path[len(path)-1].(schema.Group); isGroup {
			path = path[:len(path)-1]
		}
	}
	out := pyval.NewList()
	for _, seg := range path {
		out.Items = append(out.Items, jsonSegment(seg))
	}
	return out
}

func jsonSegment(seg any) any {
	if se, ok := seg.(pyval.StrEnum); ok {
		return se.Value
	}
	switch v := seg.(type) {
	case int:
		return int64(v)
	case int64:
		return v
	default:
		return pyval.Str(seg)
	}
}

func jsonValue(val any) any {
	if se, ok := val.(pyval.StrEnum); ok {
		return se.Value
	}
	switch v := val.(type) {
	case nil, bool, float64, string, int64:
		return v
	case int:
		return int64(v)
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range v.Items {
			out.Items = append(out.Items, jsonValue(item))
		}
		return out
	case pyval.Tuple:
		out := pyval.NewList()
		for _, item := range v {
			out.Items = append(out.Items, jsonValue(item))
		}
		return out
	case []any:
		out := pyval.NewList()
		for _, item := range v {
			out.Items = append(out.Items, jsonValue(item))
		}
		return out
	case []string:
		out := pyval.NewList()
		for _, item := range v {
			out.Items = append(out.Items, item)
		}
		return out
	default:
		return pyval.Str(val)
	}
}

func jsonPlaceholdersAny(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	if len(m) == 0 {
		return d
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_ = d.Set(k, jsonValue(m[k]))
	}
	return d
}

func jsonPlaceholdersStr(m map[string]string, order []string) *pyval.Dict {
	d := pyval.NewDict()
	if len(m) == 0 {
		return d
	}
	seen := make(map[string]bool, len(order))
	for _, k := range order {
		if v, ok := m[k]; ok {
			_ = d.Set(k, v)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		_ = d.Set(k, m[k])
	}
	return d
}

func isHomeAssistantError(err error) bool {
	var hae *core.HomeAssistantError
	var snf *core.ServiceNotFound
	var sv *core.ServiceValidationError
	return errors.As(err, &hae) || errors.As(err, &snf) || errors.As(err, &sv)
}

// read is read_config: the file's data, or the empty config when the
// file is missing or empty.
func (v *View) read(path string) (any, error) {
	var current any
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
		l := &hayaml.Loader{ConfigDir: filepath.Dir(path)}
		y, err := l.LoadFile(path)
		if err != nil {
			return nil, err
		}
		if current, err = hayaml.ToPy(y, hayaml.NewRefs()); err != nil {
			return nil, err
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if !pyval.Truthy(current) {
		if v.IDBased {
			return pyval.NewList(), nil
		}
		return pyval.NewDict(), nil
	}
	return current, nil
}

// get is _get_value: nil when there is none.
func (v *View) get(data any, key string) any {
	if v.IDBased {
		l, _ := data.(*pyval.List)
		if l == nil {
			return nil
		}
		for _, x := range l.Items {
			if d, ok := x.(*pyval.Dict); ok {
				if id, ok := d.GetStr("id"); ok && id == key {
					return d
				}
			}
		}
		return nil
	}
	d, _ := data.(*pyval.Dict)
	if d == nil {
		return nil
	}
	x, _ := d.GetStr(key)
	return x
}

// write is _write_value.
func (v *View) write(data any, key string, value any) any {
	if v.Write != nil {
		return v.Write(data, key, value)
	}
	nv, _ := value.(*pyval.Dict)
	if v.IDBased {
		cur, _ := v.get(data, key).(*pyval.Dict)
		if cur == nil {
			cur = pyval.DictOf("id", key)
			l, ok := data.(*pyval.List)
			if !ok {
				l = pyval.NewList()
				data = l
			}
			l.Items = append(l.Items, cur)
		}
		update(cur, nv)
		return data
	}
	d, ok := data.(*pyval.Dict)
	if !ok {
		d = pyval.NewDict()
		data = d
	}
	cur, _ := d.GetStr(key)
	cd, ok := cur.(*pyval.Dict)
	if !ok {
		cd = pyval.NewDict()
		_ = d.Set(key, cd)
	}
	update(cd, nv)
	return data
}

// update is dict.update.
func update(dst, src *pyval.Dict) {
	if src == nil {
		return
	}
	for i := range src.Len() {
		k, x := src.At(i)
		_ = dst.Set(k, x)
	}
}

// delete is _delete_value.
func (v *View) delete(data any, key string) any {
	if v.IDBased {
		l, ok := data.(*pyval.List)
		if !ok {
			return data
		}
		for i, x := range l.Items {
			if d, ok := x.(*pyval.Dict); ok {
				if id, ok := d.GetStr("id"); ok && id == key {
					l.Items = append(l.Items[:i:i], l.Items[i+1:]...)
					break
				}
			}
		}
		return l
	}
	if d, ok := data.(*pyval.Dict); ok {
		d.Delete(key)
	}
	return data
}

// writeFile is _write: dump then write atomically.
func writeFile(path string, data any) error {
	b, err := hayaml.Dump(hayaml.FromPy(data))
	if err != nil {
		return err
	}
	return storage.WriteAtomic(path, b, false)
}
