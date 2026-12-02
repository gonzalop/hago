package httpapi

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// MaxClientSize is the default request body limit (server.MAX_CLIENT_SIZE).
const MaxClientSize = 16 << 20

// minCompressedResponseSize is MIN_COMPRESSED_RESPONSE_SIZE: smaller JSON
// responses are sent uncompressed.
const minCompressedResponseSize = 1024

// HandlerFunc serves one method of a view. A returned error becomes the
// response: *StatusError as is, schema.Invalid 400, core.ServiceNotFound
// 500, core.Unauthorized 401, anything else 500.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// View is HomeAssistantView: handlers by method on one or more URLs.
// URLs use net/http patterns ("/api/states/{entity_id}").
type View struct {
	URL       string
	ExtraURLs []string
	Name      string
	// NoAuth serves the view without authentication (requires_auth=False).
	NoAuth bool
	// CORSAllowed allows any origin; otherwise the configured origins.
	CORSAllowed bool
	// MaxBodySize limits request bodies; 0 means MaxClientSize.
	MaxBodySize int64
	// Methods maps "GET", "POST", ... to handlers.
	Methods map[string]HandlerFunc
}

// StatusError is an HTTP error response (aiohttp's HTTPException): the
// body is "<code>: <reason>" unless Text is set.
type StatusError struct {
	Code    int
	Text    string
	Headers http.Header
}

func (e *StatusError) Error() string { return e.body() }

func (e *StatusError) body() string {
	if e.Text != "" {
		return e.Text
	}
	return fmt.Sprintf("%d: %s", e.Code, http.StatusText(e.Code))
}

// Errorf returns a StatusError with a custom text body.
func Errorf(code int, format string, args ...any) *StatusError {
	return &StatusError{Code: code, Text: fmt.Sprintf(format, args...)}
}

// WriteError writes err as aiohttp would render the HTTPException.
func WriteError(w http.ResponseWriter, code int) {
	(&StatusError{Code: code}).write(w)
}

func (e *StatusError) write(w http.ResponseWriter) {
	for k, vs := range e.Headers {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(e.Code)
	_, _ = w.Write([]byte(e.body()))
}

// wrap is request_handler_factory.
func (s *Server) wrap(v *View, h HandlerFunc) http.HandlerFunc {
	limit := v.MaxBodySize
	if limit == 0 {
		limit = MaxClientSize
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if st := s.hass.State(); st == core.StateStopping || st == core.StateFinalWrite {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ri := Info(r)
		if !v.NoAuth && !ri.Authenticated {
			ri.unauthorized = true
			if prefix, err := s.CurrentRequestURL(r); err == nil {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+prefix+`/.well-known/oauth-protected-resource"`)
			}
			WriteError(w, http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		err := h(w, r)
		if err == nil {
			return
		}
		var se *StatusError
		switch {
		case errors.As(err, &se):
		case isType[*schema.Invalid](err):
			se = &StatusError{Code: http.StatusBadRequest}
		case isType[*core.ServiceNotFound](err):
			se = &StatusError{Code: http.StatusInternalServerError}
		case isType[*core.Unauthorized](err):
			se = &StatusError{Code: http.StatusUnauthorized}
		case isType[*http.MaxBytesError](err):
			se = &StatusError{Code: http.StatusRequestEntityTooLarge}
		default:
			// Not an HTTP exception: aiohttp's own 500 page.
			s.log.Error("Error handling request", "path", r.URL.Path, "err", err)
			se = &StatusError{Code: http.StatusInternalServerError, Text: "500 Internal Server Error\n\nServer got itself in trouble"}
		}
		if se.Code == http.StatusUnauthorized {
			ri.unauthorized = true
		}
		se.write(w)
	}
}

func isType[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

// ReadJSON is RequestDataValidator: it decodes and validates the JSON
// body. On failure it writes HA's 400 and returns (nil, the write's
// error). allowEmpty treats an empty body as {}.
func ReadJSON(w http.ResponseWriter, r *http.Request, log *slog.Logger, s *schema.Dict, allowEmpty bool) (*pyval.Dict, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	raw, err := pyval.FromJSON(b)
	if err != nil {
		if !allowEmpty || len(b) > 0 {
			log.Error("Invalid JSON received")
			return nil, JSONMessage(w, r, http.StatusBadRequest, "Invalid JSON.", "")
		}
		raw = pyval.NewDict()
	}
	v, err := s.Validate(raw)
	if err != nil {
		log.Error(fmt.Sprintf("Data does not match schema: %v", err))
		return nil, JSONMessage(w, r, http.StatusBadRequest, "Message format incorrect: "+err.Error(), "")
	}
	d, _ := v.(*pyval.Dict)
	return d, nil
}

// JSON writes v as HA's JSON (orjson) with status; bodies over 1 KiB are
// gzip-compressed when the client accepts it.
func JSON(w http.ResponseWriter, r *http.Request, status int, v any) error {
	b, err := pyval.Orjson(v)
	if err != nil {
		return fmt.Errorf("Unable to serialize to JSON: %w", err)
	}
	return WriteBody(w, r, status, "application/json", b)
}

// JSONMessage writes {"message": msg} (json_message), with "code" when set.
func JSONMessage(w http.ResponseWriter, r *http.Request, status int, msg, code string) error {
	d := pyval.DictOf("message", msg)
	if code != "" {
		_ = d.Set("code", code)
	}
	return JSON(w, r, status, d)
}

var gzipWriterPool = sync.Pool{
	New: func() any { return gzip.NewWriter(io.Discard) },
}

// WriteBody writes b with status and content type; bodies over 1 KiB are
// gzip-compressed when the client accepts it (enable_compression).
func WriteBody(w http.ResponseWriter, r *http.Request, status int, ctype string, b []byte) error {
	h := w.Header()
	h.Set("Content-Type", ctype)
	if len(b) > minCompressedResponseSize && acceptsEncoding(r, "gzip") {
		var buf bytes.Buffer
		zw := gzipWriterPool.Get().(*gzip.Writer)
		zw.Reset(&buf)
		_, _ = zw.Write(b)
		_ = zw.Close()
		zw.Reset(io.Discard)
		gzipWriterPool.Put(zw)
		b = buf.Bytes()
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
	}
	h.Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	_, err := w.Write(b)
	return err
}

// acceptsEncoding reports whether Accept-Encoding lists enc with a
// non-zero quality.
func acceptsEncoding(r *http.Request, enc string) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), enc) {
			continue
		}
		if q, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			if f, err := strconv.ParseFloat(q, 64); err == nil && f == 0 {
				return false
			}
		}
		return true
	}
	return false
}
