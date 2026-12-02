package auth

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
)

// formField is one item of aiohttp's request.post() MultiDict.
type formField struct {
	Key, Value string
	// File marks a multipart file part (a FileField, not a str).
	File bool
}

// postForm is aiohttp's request.post(): url-encoded or multipart bodies;
// any other content type reads as empty.
func postForm(r *http.Request) ([]formField, error) {
	// A missing header is application/octet-stream in aiohttp: no fields.
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return nil, nil
	}
	mt, params, _ := mime.ParseMediaType(ct)
	switch mt {
	case "", "application/x-www-form-urlencoded":
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if len(b) == 0 {
			return nil, nil
		}
		return parseQSL(strings.TrimRight(string(b), " \t\n\r\x0b\x0c")), nil
	case "multipart/form-data":
		return readMultipart(r.Body, params["boundary"])
	}
	return nil, nil
}

func readMultipart(body io.Reader, boundary string) ([]formField, error) {
	if boundary == "" {
		return nil, errors.New("multipart boundary missing")
	}
	mr := multipart.NewReader(body, boundary)
	var out []formField
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, p); err != nil {
			return nil, err
		}
		out = append(out, formField{Key: p.FormName(), Value: buf.String(), File: p.FileName() != ""})
	}
}

// parseQSL is urllib.parse.parse_qsl(s, keep_blank_values=True).
func parseQSL(s string) []formField {
	var out []formField
	for part := range strings.SplitSeq(s, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		out = append(out, formField{Key: unquotePlus(k), Value: unquotePlus(v)})
	}
	return out
}

// unquotePlus is urllib.parse.unquote_plus with errors="replace".
func unquotePlus(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if !strings.Contains(s, "%") {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if hi, ok1 := hexVal(s[i+1]); ok1 {
				if lo, ok2 := hexVal(s[i+2]); ok2 {
					b = append(b, hi<<4|lo)
					i += 2
					continue
				}
			}
		}
		b = append(b, s[i])
	}
	return strings.ToValidUTF8(string(b), "�")
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// formGet is MultiDict.get: the first value.
func formGet(f []formField, key string) (string, bool) {
	for _, x := range f {
		if x.Key == key {
			return x.Value, true
		}
	}
	return "", false
}
