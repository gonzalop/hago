package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func loadCases(t *testing.T) *pyval.Dict {
	t.Helper()
	b, err := os.ReadFile("../../../testdata/golden/auth/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyval.FromJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyval.Dict)
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

func items(v any) []any {
	if v == nil {
		return nil
	}
	return v.(*pyval.List).Items
}

func ns(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func show(s *string) string {
	if s == nil {
		return "None"
	}
	return "'" + *s + "'"
}

func TestGoldenURLParse(t *testing.T) {
	for _, c := range items(get(loadCases(t), "urlparse")) {
		d := c.(*pyval.Dict)
		in := get(d, "url").(string)
		u, err := urlparse(in)
		if want, ok := get(d, "error").(string); ok {
			if err == nil || err.Error() != want {
				t.Errorf("urlparse(%q) error = %v, want %q", in, err, want)
			}
			continue
		}
		if err != nil {
			t.Errorf("urlparse(%q): %v", in, err)
			continue
		}
		got := []string{u.Scheme, u.Netloc, u.Path, u.Params, u.Query, u.Fragment}
		want := []string{}
		for _, k := range []string{"scheme", "netloc", "path", "params", "query", "fragment"} {
			want = append(want, get(d, k).(string))
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("urlparse(%q) = %q, want %q", in, got, want)
		}
		user, pw := u.userinfo()
		if show(u.Hostname()) != show(ns(get(d, "hostname"))) || show(user) != show(ns(get(d, "username"))) ||
			show(pw) != show(ns(get(d, "password"))) {
			t.Errorf("urlparse(%q) host/user/pw = %s %s %s", in, show(u.Hostname()), show(user), show(pw))
		}
		port, err := u.Port()
		if pe, ok := get(d, "port_error").(string); ok {
			if err == nil || err.Error() != pe {
				t.Errorf("urlparse(%q).port error = %v, want %q", in, err, pe)
			}
		} else {
			wp, _ := get(d, "port").(int64)
			if err != nil || (port == nil) != (get(d, "port") == nil) || (port != nil && int64(*port) != wp) {
				t.Errorf("urlparse(%q).port = %v %v, want %v", in, port, err, get(d, "port"))
			}
		}
	}
}

func TestGoldenURLJoin(t *testing.T) {
	for _, c := range items(get(loadCases(t), "urljoin")) {
		d := c.(*pyval.Dict)
		b, u, want := get(d, "base").(string), get(d, "url").(string), get(d, "result").(string)
		if got, err := urljoin(b, u); err != nil || got != want {
			t.Errorf("urljoin(%q, %q) = %q %v, want %q", b, u, got, err, want)
		}
	}
}

func TestGoldenClientID(t *testing.T) {
	for _, c := range items(get(loadCases(t), "client_id")) {
		d := c.(*pyval.Dict)
		cid, s, n, want := get(d, "client_id").(string), get(d, "scheme").(string), get(d, "netloc").(string), get(d, "result").(bool)
		if got := VerifyClientID(cid, s, n); got != want {
			t.Errorf("verify_client_id(%q, %s, %s) = %v, want %v", cid, s, n, got, want)
		}
	}
}

func TestGoldenLoopback(t *testing.T) {
	for _, c := range items(get(loadCases(t), "loopback")) {
		d := c.(*pyval.Dict)
		uri := get(d, "uri").(string)
		got, ok := withoutLoopbackPort(uri)
		var gp *string
		if ok {
			gp = &got
		}
		if show(gp) != show(ns(get(d, "result"))) {
			t.Errorf("_without_loopback_port(%q) = %s, want %s", uri, show(gp), show(ns(get(d, "result"))))
		}
	}
}

func strList(v any) []string {
	out := []string{}
	for _, x := range items(v) {
		out = append(out, x.(string))
	}
	return out
}

func TestGoldenLinkTags(t *testing.T) {
	for _, c := range items(get(loadCases(t), "link_tags")) {
		d := c.(*pyval.Dict)
		u, body := get(d, "url").(string), get(d, "body").(string)
		got := linkTagRedirectURIs(u, []byte(body))
		if strings.Join(got, " ") != strings.Join(strList(get(d, "result")), " ") {
			t.Errorf("link tags %q in %s = %q, want %q", body, u, got, strList(get(d, "result")))
		}
	}
}

func latin1(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		b = append(b, byte(r))
	}
	return b
}

func TestGoldenMetadata(t *testing.T) {
	v := &Verifier{}
	for _, c := range items(get(loadCases(t), "metadata")) {
		d := c.(*pyval.Dict)
		u := get(d, "url").(string)
		body := latin1(get(d, "body").(string))
		got := v.metadataRedirectURIs(u, body, int(get(d, "status").(int64)), get(d, "redirected").(bool))
		if strings.Join(got, " ") != strings.Join(strList(get(d, "result")), " ") {
			t.Errorf("metadata %s %q = %q, want %q", u, body, got, strList(get(d, "result")))
		}
	}
}

// fixedFetch serves one page with the given redirect URIs as link tags.
func TestGoldenRedirect(t *testing.T) {
	for _, c := range items(get(loadCases(t), "redirect")) {
		d := c.(*pyval.Dict)
		fetched := strList(get(d, "fetched"))
		var calls []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for _, u := range fetched {
				_, _ = w.Write([]byte(`<link rel="redirect_uri" href="` + u + `">`))
			}
		}))
		v := &Verifier{Client: &http.Client{Transport: rewriteTransport{srv.URL, &calls}}}
		got := v.VerifyRedirectURI(context.Background(), get(d, "client_id").(string), get(d, "redirect_uri").(string),
			get(d, "allow_loopback").(bool), get(d, "scheme").(string), get(d, "netloc").(string))
		srv.Close()
		if got != get(d, "result").(bool) || strings.Join(calls, " ") != strings.Join(strList(get(d, "fetch_calls")), " ") {
			t.Errorf("verify_redirect_uri(%s) = %v (fetched %q), want %v (fetched %q)", pyval.Repr(d), got, calls,
				get(d, "result"), strList(get(d, "fetch_calls")))
		}
	}
}

// rewriteTransport sends every request to one test server, recording the
// URL asked for.
type rewriteTransport struct {
	base  string
	calls *[]string
}

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	*rt.calls = append(*rt.calls, r.URL.String())
	r2 := r.Clone(r.Context())
	u := *r.URL
	u.Scheme, u.Host = "http", strings.TrimPrefix(rt.base, "http://")
	r2.URL = &u
	return http.DefaultTransport.RoundTrip(r2)
}

// A body without Content-Type is application/octet-stream to aiohttp:
// request.post() is empty, so nothing is revoked.
func TestPostFormNoContentType(t *testing.T) {
	r := httptest.NewRequest("POST", "/auth/revoke", strings.NewReader("token=x"))
	r.Header.Del("Content-Type")
	if f, err := postForm(r); err != nil || len(f) != 0 {
		t.Fatalf("got %v %v", f, err)
	}
	r = httptest.NewRequest("POST", "/auth/revoke", strings.NewReader("token=a+b%2"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if f, _ := postForm(r); len(f) != 1 || f[0].Value != "a b%2" {
		t.Fatalf("got %v", f)
	}
}
