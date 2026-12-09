package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sbroekhoven/redirects"
)

func newTestConfig(t *testing.T) *config {
	t.Helper()
	t.Setenv("RATE_LIMIT_PER_MINUTE", "")
	t.Setenv("TRUST_PROXY", "")
	t.Setenv("TINYLYTICS_SITE", "")
	c, err := newConfig()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func postForm(h http.Handler, form url.Values, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestFormPage(t *testing.T) {
	h := newTestConfig(t).handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="url"`) {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	for _, header := range []string{"Content-Security-Policy", "X-Frame-Options", "X-Content-Type-Options", "Referrer-Policy"} {
		if rec.Header().Get(header) == "" {
			t.Errorf("missing header %s", header)
		}
	}
}

func TestSiteURL(t *testing.T) {
	c := newTestConfig(t)
	render := func() string {
		rec := httptest.NewRecorder()
		c.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec.Body.String()
	}

	if body := render(); strings.Contains(body, `rel="canonical"`) {
		t.Error("canonical link shown without SITE_URL")
	}
	if body := render(); !strings.Contains(body, `href="https://suspiciousbytes.com"`) {
		t.Error("footer link to suspiciousbytes.com is missing")
	}

	t.Setenv("SITE_URL", "https://unshorten.suspiciousbytes.com/")
	c = newTestConfig(t)
	if body := render(); !strings.Contains(body, `<link rel="canonical" href="https://unshorten.suspiciousbytes.com/">`) {
		t.Errorf("canonical link missing or wrong")
	}
}

func TestTinylytics(t *testing.T) {
	get := func(c *config) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec
	}

	rec := get(newTestConfig(t))
	if strings.Contains(rec.Body.String(), "tinylytics") || strings.Contains(rec.Header().Get("Content-Security-Policy"), "tinylytics") {
		t.Error("tinylytics present while turned off")
	}

	t.Setenv("TINYLYTICS_SITE", "xHK1pSAyBSXMLem_4FqG")
	c, err := newConfig()
	if err != nil {
		t.Fatal(err)
	}
	rec = get(c)
	if !strings.Contains(rec.Body.String(), `<script defer src="https://tinylytics.app/js/script.js" data-site="xHK1pSAyBSXMLem_4FqG"></script>`) {
		t.Error("script tag missing")
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self' https://tinylytics.app") {
		t.Errorf("CSP doesn't allow the script: %s", csp)
	}

	t.Setenv("TINYLYTICS_SITE", `x" onload="alert(1)`)
	if _, err := newConfig(); err == nil {
		t.Error("invalid site ID was accepted")
	}
}

func TestHealthz(t *testing.T) {
	h := newTestConfig(t).handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("got %d", rec.Code)
	}
}

func TestLookupResults(t *testing.T) {
	c := newTestConfig(t)
	var gotURL string
	c.lookup = func(ctx context.Context, u string) *redirects.Data {
		gotURL = u
		return &redirects.Data{
			URL:      u,
			Warnings: []string{"no scheme given, assumed http://"},
			Redirects: []*redirects.Redirects{
				{Number: 0, StatusCode: 301, URL: "http://short.example/abc", Protocol: "HTTP/1.1", TLSVersion: "N/A"},
				{Number: 1, StatusCode: 200, URL: "https://long.example/<b>", Protocol: "HTTP/2.0", TLSVersion: "TLS 1.3", InsecureDowngrade: false},
			},
		}
	}

	rec := postForm(c.handler(), url.Values{"url": {"  short.example/abc  "}}, func(r *http.Request) {
		r.URL.RawQuery = "url=http://ignored.example"
	})
	body := rec.Body.String()

	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	if gotURL != "short.example/abc" {
		t.Errorf("lookup got %q, want trimmed form value", gotURL)
	}
	for _, want := range []string{
		"assumed http://",                // warning shown
		`<th scope="row">1</th>`,         // hops counted from 1
		`<th scope="row">2</th>`,         //
		"<td>none",                       // N/A shown as none
		"https://long.example/&lt;b&gt;", // escaped
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body is missing %q", want)
		}
	}
}

func TestBlocksPrivateAddresses(t *testing.T) {
	h := newTestConfig(t).handler()
	rec := postForm(h, url.Values{"url": {"http://127.0.0.1/"}}, nil)
	if !strings.Contains(rec.Body.String(), "not a public address") {
		t.Errorf("private address was not blocked: %s", rec.Body.String())
	}
}

func TestOversizedBody(t *testing.T) {
	h := newTestConfig(t).handler()
	rec := postForm(h, url.Values{"url": {strings.Repeat("a", 70<<10)}}, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("got %d, want 413", rec.Code)
	}
}

func TestCrossSitePost(t *testing.T) {
	h := newTestConfig(t).handler()
	rec := postForm(h, url.Values{"url": {"example.com"}}, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	})
	if rec.Code != http.StatusForbidden {
		t.Errorf("got %d, want 403", rec.Code)
	}
}

func TestRateLimit(t *testing.T) {
	c := newTestConfig(t)
	c.limiter = newRateLimiter(1.0/60, 2)
	c.lookup = func(ctx context.Context, u string) *redirects.Data { return &redirects.Data{URL: u} }
	h := c.handler()

	for i, want := range []int{200, 200, 429} {
		rec := postForm(h, url.Values{"url": {"example.com"}}, nil)
		if rec.Code != want {
			t.Errorf("request %d: got %d, want %d", i+1, rec.Code, want)
		}
	}
	// Another IP has its own bucket
	rec := postForm(h, url.Values{"url": {"example.com"}}, func(r *http.Request) { r.RemoteAddr = "192.0.2.99:1234" })
	if rec.Code != http.StatusOK {
		t.Errorf("other IP: got %d", rec.Code)
	}
}

func TestRateLimiterRefills(t *testing.T) {
	l := newRateLimiter(1, 1)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }

	if !l.allow("a") || l.allow("a") {
		t.Fatal("burst of 1 not respected")
	}
	now = now.Add(1100 * time.Millisecond)
	if !l.allow("a") {
		t.Error("token not refilled after a second")
	}
	now = now.Add(2 * time.Minute)
	l.allow("b")
	if _, ok := l.buckets["a"]; ok {
		t.Error("idle bucket was not cleaned up")
	}
}

func TestBusy(t *testing.T) {
	c := newTestConfig(t)
	c.lookups = make(chan struct{}, 1)
	c.lookups <- struct{}{} // the only slot is taken
	rec := postForm(c.handler(), url.Values{"url": {"example.com"}}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503", rec.Code)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:4321"
	req.Header.Add("X-Forwarded-For", "6.6.6.6, 203.0.113.7")

	if got := (&config{}).clientIP(req); got != "10.0.0.5" {
		t.Errorf("without TRUST_PROXY got %s", got)
	}
	if got := (&config{TrustProxy: true}).clientIP(req); got != "203.0.113.7" {
		t.Errorf("with TRUST_PROXY got %s, want the address the proxy added", got)
	}
}
