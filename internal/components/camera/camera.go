// Package camera is the camera domain (homeassistant/components/camera):
// entities serving still images through /api/camera_proxy and MJPEG
// streams built from them, with rotating access tokens for the frontend.
//
// shortcut: no stream component (HLS, recording, preload) and no WebRTC
// providers: play_stream, record and camera/stream fail as for a camera
// without a stream source, camera/webrtc/* always answer that WebRTC is
// not supported, use_stream_for_stills is always false and JPEG stills
// are not scaled to the requested width and height.
package camera

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// Domain is the camera domain.
const Domain = "camera"

// ScanInterval is the polling interval of camera platforms.
const ScanInterval = 30 * time.Second

// TokenChangeInterval is how often the access tokens rotate.
const TokenChangeInterval = 5 * time.Minute

// MinStreamInterval is the shortest MJPEG frame interval, in seconds.
const MinStreamInterval = 0.5

// DefaultContentType is the content type of camera images.
const DefaultContentType = "image/jpeg"

// imageTimeout is CAMERA_IMAGE_TIMEOUT.
const imageTimeout = 10 * time.Second

// Features (CameraEntityFeature).
const (
	FeatureOnOff  = 1
	FeatureStream = 2
)

// States (CameraState).
const (
	StateRecording = "recording"
	StateStreaming = "streaming"
	StateIdle      = "idle"
)

// Attributes (CameraEntityStateAttribute).
const (
	AttrAccessToken     = "access_token"
	AttrModelName       = "model_name"
	AttrBrand           = "brand"
	AttrMotionDetection = "motion_detection"
)

// Services (CameraService).
const (
	ServiceEnableMotionDetection  = "enable_motion_detection"
	ServiceDisableMotionDetection = "disable_motion_detection"
	ServicePlayStream             = "play_stream"
	ServiceRecord                 = "record"
	ServiceSnapshot               = "snapshot"
)

var unrecorded = []string{AttrAccessToken, entity.AttrEntityPicture}

// Camera is a camera entity: Entity's properties, which an integration
// overrides by defining the method on its own type.
type Camera interface {
	entity.Entity
	// CameraEntity returns the embedded Entity.
	CameraEntity() *Entity
	IsOn() bool
	IsRecording() bool
	IsStreaming() bool
	Brand() *string
	Model() *string
	MotionDetectionEnabled() bool
	FrameInterval() float64
	// CameraImage is async_camera_image: the current image, or nil.
	CameraImage(ctx context.Context, width, height *int) ([]byte, error)
}

// TurnOner is a camera with async_turn_on; without it turn_on raises
// NotImplementedError, as do the other optional methods.
type TurnOner interface{ TurnOn(context.Context) error }

// TurnOffer is a camera with async_turn_off.
type TurnOffer interface{ TurnOff(context.Context) error }

// MJPEGStreamer is an optional interface for cameras that serve a native
// MJPEG stream (Camera.handle_async_mjpeg_stream). Returning handled=false
// (or an error before writing headers) produces 502 Bad Gateway.
type MJPEGStreamer interface {
	HandleMJPEGStream(w http.ResponseWriter, r *http.Request) (handled bool, err error)
}

// MotionEnabler is a camera with async_enable_motion_detection.
type MotionEnabler interface{ EnableMotionDetection(context.Context) error }

// MotionDisabler is a camera with async_disable_motion_detection.
type MotionDisabler interface{ DisableMotionDetection(context.Context) error }

// Entity is the base of camera entities (Camera). Embed it and implement
// CameraImage.
type Entity struct {
	entity.Base
	// AttrIsOn is _attr_is_on; unset is true.
	AttrIsOn                   entity.Opt[bool]
	AttrIsRecording            bool
	AttrIsStreaming            bool
	AttrBrand                  *string
	AttrModel                  *string
	AttrMotionDetectionEnabled bool
	// AttrFrameInterval is _attr_frame_interval; unset is MinStreamInterval.
	AttrFrameInterval entity.Opt[float64]
	// ContentType is content_type; empty is DefaultContentType.
	ContentType string

	tokMu  sync.Mutex
	tokens []string // access_tokens: the last two
}

var _ Camera = (*Entity)(nil)

// CameraEntity implements Camera.
func (e *Entity) CameraEntity() *Entity { return e }

func (e *Entity) self() Camera {
	if v, ok := e.Self().(Camera); ok && v.CameraEntity() == e {
		return v
	}
	return e
}

// IsOn implements Camera.
func (e *Entity) IsOn() bool {
	if v, ok := e.AttrIsOn.Get(); ok {
		return v
	}
	return true
}

// IsRecording implements Camera.
func (e *Entity) IsRecording() bool { return e.AttrIsRecording }

// IsStreaming implements Camera.
func (e *Entity) IsStreaming() bool { return e.AttrIsStreaming }

// Brand implements Camera.
func (e *Entity) Brand() *string { return e.AttrBrand }

// Model implements Camera.
func (e *Entity) Model() *string { return e.AttrModel }

// MotionDetectionEnabled implements Camera.
func (e *Entity) MotionDetectionEnabled() bool { return e.AttrMotionDetectionEnabled }

// FrameInterval implements Camera.
func (e *Entity) FrameInterval() float64 {
	if v, ok := e.AttrFrameInterval.Get(); ok {
		return v
	}
	return MinStreamInterval
}

// CameraImage implements Camera: camera_image is not implemented.
func (e *Entity) CameraImage(context.Context, *int, *int) ([]byte, error) {
	return nil, entity.ErrNotImplemented
}

// contentType is content_type.
func (e *Entity) contentType() string {
	if e.ContentType == "" {
		return DefaultContentType
	}
	return e.ContentType
}

// SupportedFeatures is _attr_supported_features, CameraEntityFeature(0)
// by default.
func (e *Entity) SupportedFeatures() *int64 {
	if f := e.Attr.SupportedFeatures; f != nil {
		return f
	}
	var zero int64
	return &zero
}

// ShouldPoll is _attr_should_poll's default, false.
func (e *Entity) ShouldPoll() bool {
	if v, ok := e.Attr.ShouldPoll.Get(); ok {
		return v
	}
	return false
}

// newToken is hex(getrandbits(256))[2:]; tests replace it.
var newToken = func() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	if s := strings.TrimLeft(hex.EncodeToString(b), "0"); s != "" {
		return s
	}
	return "0"
}

// token returns the current access token, creating the first one
// (Camera.__init__).
func (e *Entity) token() string {
	e.tokMu.Lock()
	defer e.tokMu.Unlock()
	if len(e.tokens) == 0 {
		e.tokens = []string{newToken()}
	}
	return e.tokens[len(e.tokens)-1]
}

// UpdateToken is async_update_token: a new access token; the previous one
// stays valid until the next rotation.
func (e *Entity) UpdateToken() {
	e.token()
	e.tokMu.Lock()
	e.tokens = append(e.tokens[len(e.tokens)-1:], newToken())
	e.tokMu.Unlock()
}

// ValidToken reports whether tok is one of the access tokens.
func (e *Entity) ValidToken(tok string) bool {
	e.token()
	e.tokMu.Lock()
	defer e.tokMu.Unlock()
	matched := 0
	for _, t := range e.tokens {
		matched |= subtle.ConstantTimeCompare([]byte(t), []byte(tok))
	}
	return matched == 1
}

// EntityPicture is the camera proxy URL with the access token, unless
// _attr_entity_picture is set.
func (e *Entity) EntityPicture() *string {
	if p := e.Attr.EntityPicture; p != nil {
		return p
	}
	s := "/api/camera_proxy/" + e.EntityID() + "?token=" + e.token()
	return &s
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

// State is recording, streaming or idle (final).
func (e *Entity) State() any {
	u := e.self()
	switch {
	case u.IsRecording():
		return StateRecording
	case u.IsStreaming():
		return StateStreaming
	}
	return StateIdle
}

// StateAttributes is the access token, model, brand and motion detection
// (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	u := e.self()
	d := pyval.DictOf(AttrAccessToken, e.token())
	if m := u.Model(); m != nil && *m != "" {
		_ = d.Set(AttrModelName, *m)
	}
	if b := u.Brand(); b != nil && *b != "" {
		_ = d.Set(AttrBrand, *b)
	}
	if u.MotionDetectionEnabled() {
		_ = d.Set(AttrMotionDetection, true)
	}
	return d
}

// Image is a camera image.
type Image struct {
	ContentType string
	Content     []byte
}

// FromEntityID is get_camera_from_entity_id.
func FromEntityID(m *entity.Manager, entityID string) (Camera, error) {
	c := m.Component(Domain)
	if c == nil {
		return nil, &core.HomeAssistantError{Msg: "Camera integration not set up"}
	}
	cam, ok := c.Entity(entityID).(Camera)
	if !ok {
		return nil, translated("camera_not_found", entityID)
	}
	if !cam.IsOn() {
		return nil, translated("camera_off", entityID)
	}
	return cam, nil
}

// GetImage is async_get_image: the camera's image within the timeout.
func GetImage(ctx context.Context, m *entity.Manager, entityID string, width, height *int) (*Image, error) {
	cam, err := FromEntityID(m, entityID)
	if err != nil {
		return nil, err
	}
	return getImage(ctx, cam, imageTimeout, width, height)
}

// getImage is _async_get_image.
//
// shortcut: the image is not scaled (scale_jpeg_camera_image).
func getImage(ctx context.Context, cam Camera, timeout time.Duration, width, height *int) (*Image, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	b, err := cam.CameraImage(ctx, width, height)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	if err == nil && len(b) > 0 {
		return &Image{ContentType: cam.CameraEntity().contentType(), Content: b}, nil
	}
	return nil, &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: "image_unavailable"}}
}

func translated(key, entityID string) error {
	return &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: key,
		Placeholders: map[string]string{"entity_id": entityID}}}
}

// Setup creates the camera component (async_setup): its services and the
// access token rotation.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	setupServices(m, c)
	h := m.Hass()
	cancel := h.TrackTimeInterval(TokenChangeInterval, func(time.Time) {
		for _, e := range c.Entities() {
			if cam, ok := e.(Camera); ok {
				cam.CameraEntity().UpdateToken()
				entity.WriteState(e)
			}
		}
	})
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { cancel() })
	return c
}
