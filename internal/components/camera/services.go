package camera

// This file is HA's components/camera/services.py.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// outputFormats is stream's OUTPUT_FORMATS.
var outputFormats = []any{"hls"}

// templateV is cv.template; the value is the template source.
func templateV(m *entity.Manager) schema.Validator {
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return nil, schema.Errorf("template value is None")
		case *pyval.List, *pyval.Dict:
			return nil, schema.Errorf("template value should be a string")
		}
		src := pyval.Str(v)
		if t := m.Templates(); t.Check != nil {
			if err := t.Check(src); err != nil {
				return nil, schema.Errorf("invalid template (" + err.Error() + ")")
			}
		}
		return src, nil
	}
}

// render is Template.async_render of a validated template.
func render(m *entity.Manager, src string) (string, error) {
	t := m.Templates()
	if t.Render == nil {
		return strings.TrimSpace(src), nil
	}
	v, err := t.Render(src)
	if err != nil {
		return "", err
	}
	return pyval.Str(v), nil
}

// entitiesDomain is cv.entities_domain.
func entitiesDomain(domain string) schema.Validator {
	return func(v any) (any, error) {
		out, err := entity.EntityIDs(v)
		if err != nil {
			return nil, err
		}
		for _, id := range out.(*pyval.List).Items {
			if d, _, _ := strings.Cut(id.(string), "."); d != domain {
				return nil, schema.Errorf(fmt.Sprintf("Entity ID '%s' does not belong to domain '%s'", id, domain))
			}
		}
		return out, nil
	}
}

func setupServices(m *entity.Manager, c *entity.Component) {
	method := func(name string, fn func(context.Context, entity.Entity) (bool, error)) {
		c.RegisterEntityService(name, entity.Service{
			Func: func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
				ok, err := fn(ctx, e)
				if !ok {
					return nil, entity.ErrNotImplemented
				}
				return nil, err
			}})
	}
	method(ServiceEnableMotionDetection, func(ctx context.Context, e entity.Entity) (bool, error) {
		if x, ok := e.(MotionEnabler); ok {
			return true, x.EnableMotionDetection(ctx)
		}
		return false, nil
	})
	method(ServiceDisableMotionDetection, func(ctx context.Context, e entity.Entity) (bool, error) {
		if x, ok := e.(MotionDisabler); ok {
			return true, x.DisableMotionDetection(ctx)
		}
		return false, nil
	})
	method(entity.ServiceTurnOff, func(ctx context.Context, e entity.Entity) (bool, error) {
		if x, ok := e.(TurnOffer); ok {
			return true, x.TurnOff(ctx)
		}
		return false, nil
	})
	method(entity.ServiceTurnOn, func(ctx context.Context, e entity.Entity) (bool, error) {
		if x, ok := e.(TurnOner); ok {
			return true, x.TurnOn(ctx)
		}
		return false, nil
	})
	asCamera := func(fn func(context.Context, Camera, *core.ServiceCall) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			cam, ok := e.(Camera)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, fn(ctx, cam, call)
		}
	}
	tv := templateV(m)
	c.RegisterEntityService(ServiceSnapshot, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required("filename"), tv)},
		Func: asCamera(func(ctx context.Context, cam Camera, call *core.ServiceCall) error {
			return snapshot(ctx, m, cam, call)
		})})
	c.RegisterEntityService(ServicePlayStream, entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Required("media_player"), entitiesDomain("media_player")),
			schema.F(schema.Default("format", "hls"), schema.In(outputFormats...)),
		},
		Func: asCamera(func(_ context.Context, cam Camera, _ *core.ServiceCall) error {
			// shortcut: no stream (async_stream_endpoint_url).
			return translated("stream_not_supported", cam.EntityBase().EntityID())
		})})
	c.RegisterEntityService(ServiceRecord, entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Required("filename"), tv),
			schema.F(schema.Default("duration", int64(30)), schema.CoerceInt),
			schema.F(schema.Default("lookback", int64(0)), schema.CoerceInt),
		},
		Func: asCamera(func(_ context.Context, cam Camera, _ *core.ServiceCall) error {
			// shortcut: no stream (async_create_stream).
			id := cam.EntityBase().EntityID()
			return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "record_not_supported",
				Placeholders: map[string]string{"entity_id": id}}
		})})
}

// snapshot is _async_handle_snapshot_service.
func snapshot(ctx context.Context, m *entity.Manager, cam Camera, call *core.ServiceCall) error {
	src, _ := call.Data.GetStr("filename")
	file, err := render(m, src.(string))
	if err != nil {
		return err
	}
	if !m.IsAllowedPath(file) {
		return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "path_not_allowed",
			Placeholders: map[string]string{"filename": file}}
	}
	ictx, cancel := context.WithTimeout(ctx, imageTimeout)
	defer cancel()
	img, err := cam.CameraImage(ictx, nil, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: "snapshot_timeout",
			Placeholders: map[string]string{"timeout": strconv.Itoa(int(imageTimeout.Seconds()))}}}
	}
	if err != nil {
		return err
	}
	if img == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		return osWriteError(err, file)
	}
	if err := os.WriteFile(file, img, 0o666); err != nil {
		return osWriteError(err, file)
	}
	return nil
}

// osWriteError is os_write_error.
func osWriteError(err error, path string) error {
	key := "os_write_error"
	switch {
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		key = "os_write_permission_denied"
	case errors.Is(err, syscall.ENOSPC):
		key = "os_write_no_space"
	case errors.Is(err, syscall.EROFS):
		key = "os_write_read_only"
	case errors.Is(err, syscall.ENOENT):
		key = "os_write_dir_not_found"
	}
	return &core.TranslatedError{Tr: core.Translation{Domain: "homeassistant", Key: key,
		Placeholders: map[string]string{"path": path}}}
}
