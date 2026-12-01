// Package image is the image domain (homeassistant/components/image):
// entities holding a still image (from bytes or a URL) served through
// /api/image_proxy and multipart streams, with rotating access tokens and a
// snapshot service.
package image

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the image domain.
const Domain = "image"

// ScanInterval is the polling interval of image platforms.
const ScanInterval = 30 * time.Second

// TokenChangeInterval is how often access tokens rotate.
const TokenChangeInterval = 5 * time.Minute

// DefaultContentType is DEFAULT_CONTENT_TYPE.
const DefaultContentType = "image/jpeg"

// ImageTimeout is IMAGE_TIMEOUT and GET_IMAGE_TIMEOUT.
const ImageTimeout = 10 * time.Second

// MaxImageBytes caps the size of an image fetched from AttrImageURL.
const MaxImageBytes = 32 << 20

// Attributes (ImageEntityStateAttribute / ATTR_*).
const (
	AttrAccessToken = "access_token"
	AttrFilename    = "filename"
)

// ServiceSnapshot is SERVICE_SNAPSHOT.
const ServiceSnapshot = "snapshot"

// ErrContentType is ImageContentTypeError.
var ErrContentType = &core.HomeAssistantError{Msg: "Invalid image content type"}

var unrecorded = []string{AttrAccessToken, entity.AttrEntityPicture}

// Image represents a fetched or stored image.
type Image struct {
	ContentType string
	Content     []byte
}

// ValidImageContentType validates that contentType starts with "image/"
// (case-insensitive) and returns it, or ErrContentType.
func ValidImageContentType(contentType string) (string, error) {
	prefix, _, ok := strings.Cut(contentType, "/")
	if !ok || strings.ToLower(prefix) != "image" {
		return "", ErrContentType
	}
	return contentType, nil
}

// InferImageType infers an image MIME type from the first four bytes of
// content, or returns "" when unrecognized.
func InferImageType(content []byte) string {
	if len(content) < 4 {
		return ""
	}
	switch string(content[:4]) {
	case "\x89PNG":
		return "image/png"
	case "GIF8":
		return "image/gif"
	case "RIFF":
		return "image/webp"
	case "\x49\x49\x2a\x00", "\x4d\x4d\x00\x2a":
		return "image/tiff"
	case "\xff\xd8\xff\xdb",
		"\xff\xd8\xff\xe0",
		"\xff\xd8\xff\xed",
		"\xff\xd8\xff\xee",
		"\xff\xd8\xff\xe1",
		"\xff\xd8\xff\xe2":
		return "image/jpeg"
	}
	return ""
}

// Provider is an image entity: Entity's properties and image retrieval,
// which an integration overrides on its own type.
type Provider interface {
	entity.Entity
	// ImageEntityBase returns the embedded Entity.
	ImageEntityBase() *Entity
	ContentType() string
	ImageLastUpdated() *pyval.DateTime
	ImageURL() entity.Opt[*string]
	AsyncImage(ctx context.Context) ([]byte, error)
	Image(ctx context.Context) ([]byte, error)
}

// Entity is the base of image entities (ImageEntity). Embed it and either
// implement Image, set AttrImageURL, or override AsyncImage.
type Entity struct {
	entity.Base
	// AttrContentType is _attr_content_type; unset defaults to DefaultContentType.
	AttrContentType entity.Opt[string]
	// AttrImageLastUpdated is _attr_image_last_updated.
	AttrImageLastUpdated *pyval.DateTime
	// AttrImageURL is _attr_image_url; unset is Undefined.
	AttrImageURL entity.Opt[*string]
	// VerifySSL controls TLS verification for URL fetches; nil or true verifies
	// TLS certificates.
	VerifySSL *bool
	// Client overrides the HTTP client used to fetch AttrImageURL in tests.
	Client *http.Client

	tokMu  sync.Mutex
	tokens []string

	imgMu       sync.Mutex
	cachedImage *Image
}

var _ Provider = (*Entity)(nil)

// ImageEntityBase implements Provider.
func (e *Entity) ImageEntityBase() *Entity { return e }

func (e *Entity) self() Provider {
	if v, ok := e.Self().(Provider); ok && v.ImageEntityBase() == e {
		return v
	}
	return e
}

// ShouldPoll is _attr_should_poll's default, false.
func (e *Entity) ShouldPoll() bool {
	if v, ok := e.Attr.ShouldPoll.Get(); ok {
		return v
	}
	return false
}

// ContentType returns the entity's image content type.
func (e *Entity) ContentType() string {
	e.imgMu.Lock()
	ct, ok := e.AttrContentType.Get()
	e.imgMu.Unlock()
	if ok {
		return ct
	}
	return DefaultContentType
}

// SetContentType updates AttrContentType safely.
func (e *Entity) SetContentType(ct string) {
	e.imgMu.Lock()
	e.AttrContentType = entity.Set(ct)
	e.imgMu.Unlock()
}

// ImageLastUpdated returns _attr_image_last_updated.
func (e *Entity) ImageLastUpdated() *pyval.DateTime {
	e.imgMu.Lock()
	defer e.imgMu.Unlock()
	if e.AttrImageLastUpdated == nil {
		return nil
	}
	dt := *e.AttrImageLastUpdated
	return &dt
}

// SetImageLastUpdated records t in UTC as _attr_image_last_updated.
func (e *Entity) SetImageLastUpdated(t time.Time) {
	dt := pyval.FromInstant(t.UTC(), pyval.UTC)
	e.imgMu.Lock()
	e.AttrImageLastUpdated = &dt
	e.imgMu.Unlock()
}

// ImageURL returns _attr_image_url.
func (e *Entity) ImageURL() entity.Opt[*string] {
	e.imgMu.Lock()
	defer e.imgMu.Unlock()
	return e.AttrImageURL
}

// SetImageURL updates AttrImageURL safely.
func (e *Entity) SetImageURL(u entity.Opt[*string]) {
	e.imgMu.Lock()
	e.AttrImageURL = u
	e.imgMu.Unlock()
}

// ClearCachedImage drops any cached URL image so the next fetch reloads it.
func (e *Entity) ClearCachedImage() {
	e.imgMu.Lock()
	e.cachedImage = nil
	e.imgMu.Unlock()
}

// Image is image(): synchronous image bytes, unimplemented by default.
func (e *Entity) Image(context.Context) ([]byte, error) {
	return nil, entity.ErrNotImplemented
}

// AsyncImage returns the current image bytes: from the cache, by fetching
// ImageURL when defined, or via Image(ctx).
func (e *Entity) AsyncImage(ctx context.Context) ([]byte, error) {
	e.imgMu.Lock()
	cached := e.cachedImage
	e.imgMu.Unlock()
	if cached != nil {
		return cached.Content, nil
	}
	if u, ok := e.self().ImageURL().Get(); ok {
		if u == nil || *u == "" {
			return nil, nil
		}
		img := e.loadImageFromURL(ctx, *u)
		if img == nil {
			return nil, nil
		}
		e.imgMu.Lock()
		e.cachedImage = img
		e.AttrContentType = entity.Set(img.ContentType)
		e.imgMu.Unlock()
		return img.Content, nil
	}
	return e.self().Image(ctx)
}

var (
	imageThisNet4Pref = netip.MustParsePrefix("0.0.0.0/8")

	defaultImageClient  = newImageHTTPClient(true)
	insecureImageClient = newImageHTTPClient(false)
)

func newImageHTTPClient(verifySSL bool) *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	var tr *http.Transport
	if ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.DialContext = safeImageDialContext
	if !verifySSL {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		tr.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // opt-in when VerifySSL is explicitly false
	}
	return &http.Client{
		Timeout:   ImageTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !strings.EqualFold(req.URL.Scheme, "http") && !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("disallowed redirect scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
}

func isAllowedImageIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsValid() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	if addr.Is4() && imageThisNet4Pref.Contains(addr) {
		return false
	}
	return true
}

func safeImageDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %q", host)
	}
	for _, ipAddr := range ips {
		if !isAllowedImageIP(ipAddr.IP) {
			return nil, fmt.Errorf("refusing image fetch from disallowed address %s", ipAddr.IP)
		}
	}
	dialer := &net.Dialer{Timeout: ImageTimeout, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ipAddr := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func (e *Entity) verifySSL() bool {
	return e.VerifySSL == nil || *e.VerifySSL
}

func (e *Entity) httpClient() *http.Client {
	if e.Client != nil {
		return e.Client
	}
	if e.verifySSL() {
		return defaultImageClient
	}
	return insecureImageClient
}

func (e *Entity) loadImageFromURL(ctx context.Context, rawURL string) *Image {
	u, err := url.Parse(rawURL)
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		e.logError("%s: Error getting new image from %s: unsupported URL scheme", e.EntityID(), rawURL)
		return nil
	}
	fctx, cancel := context.WithTimeout(ctx, ImageTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, rawURL, nil)
	if err != nil {
		e.logError("%s: Error getting new image from %s: %s", e.EntityID(), rawURL, err)
		return nil
	}
	resp, err := e.httpClient().Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			e.logError("%s: Timeout getting image from %s", e.EntityID(), rawURL)
		} else {
			e.logError("%s: Error getting new image from %s: %s", e.EntityID(), rawURL, err)
		}
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		e.logError("%s: Error getting new image from %s: HTTP %d", e.EntityID(), rawURL, resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxImageBytes+1))
	if err != nil {
		e.logError("%s: Error getting new image from %s: %s", e.EntityID(), rawURL, err)
		return nil
	}
	if len(body) > MaxImageBytes {
		e.logError("%s: Error getting new image from %s: image exceeds %d bytes", e.EntityID(), rawURL, MaxImageBytes)
		return nil
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = InferImageType(body)
	}
	validCT, err := ValidImageContentType(ct)
	if err != nil {
		e.logError("%s: Image from %s has invalid content type: %s", e.EntityID(), rawURL, ct)
		return nil
	}
	return &Image{ContentType: validCT, Content: body}
}

func (e *Entity) logError(format string, args ...any) {
	if h := e.Hass(); h != nil && h.Log != nil {
		h.Log.With("logger", "homeassistant.components."+Domain).Error(fmt.Sprintf(format, args...))
	}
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

func (e *Entity) token() string {
	e.tokMu.Lock()
	defer e.tokMu.Unlock()
	if len(e.tokens) == 0 {
		e.tokens = []string{newToken()}
	}
	return e.tokens[len(e.tokens)-1]
}

// UpdateToken generates a new access token; the previous one stays valid until
// the next rotation.
func (e *Entity) UpdateToken() {
	e.token()
	e.tokMu.Lock()
	e.tokens = append(e.tokens[len(e.tokens)-1:], newToken())
	e.tokMu.Unlock()
}

// ValidToken reports whether tok is one of the active access tokens.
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

// EntityPicture returns the image proxy URL with access token unless
// _attr_entity_picture is set.
func (e *Entity) EntityPicture() *string {
	if p := e.Attr.EntityPicture; p != nil {
		return p
	}
	s := "/api/image_proxy/" + e.EntityID() + "?token=" + e.token()
	return &s
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

// State is image_last_updated formatted in ISO, or nil (final).
func (e *Entity) State() any {
	dt := e.self().ImageLastUpdated()
	if dt == nil {
		return nil
	}
	return dt.IsoFormat("T")
}

// StateAttributes returns the access_token attribute (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	return pyval.DictOf(AttrAccessToken, e.token())
}

// GetImage fetches an Image from entityID within the timeout (async_get_image).
func GetImage(ctx context.Context, m *entity.Manager, entityID string, timeout time.Duration) (*Image, error) {
	c := m.Component(Domain)
	if c == nil {
		return nil, &core.HomeAssistantError{Msg: "Image integration not set up"}
	}
	imgEnt, ok := c.Entity(entityID).(Provider)
	if !ok {
		return nil, translated("entity_not_found", entityID)
	}
	if timeout <= 0 {
		timeout = ImageTimeout
	}
	return getImage(ctx, imgEnt, timeout)
}

func getImage(ctx context.Context, imgEnt Provider, timeout time.Duration) (*Image, error) {
	gctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	b, err := imgEnt.AsyncImage(gctx)
	if err == nil && len(b) > 0 {
		if ct, err := ValidImageContentType(imgEnt.ContentType()); err == nil {
			return &Image{ContentType: ct, Content: b}, nil
		}
	}
	return nil, translated("image_unavailable", imgEnt.EntityBase().EntityID())
}

func translated(key, entityID string) error {
	return &core.TranslatedError{Tr: core.Translation{
		Domain:       Domain,
		Key:          key,
		Placeholders: map[string]string{"entity_id": entityID},
	}}
}

// Setup creates the image component (async_setup), registers the snapshot
// service, and schedules token rotation.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSnapshot, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrFilename), schema.String)},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			imgEnt, ok := e.(Provider)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, snapshot(ctx, m, imgEnt, call)
		},
	})
	h := m.Hass()
	cancel := h.TrackTimeInterval(TokenChangeInterval, func(time.Time) {
		for _, e := range c.Entities() {
			if imgEnt, ok := e.(Provider); ok {
				imgEnt.ImageEntityBase().UpdateToken()
				entity.WriteState(e)
			}
		}
	})
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { cancel() })
	return c
}

func snapshot(ctx context.Context, m *entity.Manager, imgEnt Provider, call *core.ServiceCall) error {
	file, _ := call.Data.GetStr(AttrFilename)
	filename := file.(string)
	if !m.IsAllowedPath(filename) {
		return &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "path_not_allowed",
			Placeholders:      map[string]string{AttrFilename: filename},
		}
	}
	ictx, cancel := context.WithTimeout(ctx, ImageTimeout)
	defer cancel()
	data, err := imgEnt.AsyncImage(ictx)
	if err != nil {
		return err
	}
	if data == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(filename), 0o777); err != nil {
		return osWriteError(err, filename)
	}
	if err := os.WriteFile(filename, data, 0o666); err != nil {
		return osWriteError(err, filename)
	}
	return nil
}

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
	return &core.TranslatedError{Tr: core.Translation{
		Domain:       "homeassistant",
		Key:          key,
		Placeholders: map[string]string{"path": path},
	}}
}
