package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"flag"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/sbroekhoven/redirects"
)

// Templates and static files are built into the binary
//
//go:embed html static
var files embed.FS

const (
	// lookupTimeout limits one whole lookup, all hops together
	lookupTimeout = 20 * time.Second
	// hopTimeout limits a single hop
	hopTimeout = 10 * time.Second
)

type config struct {
	SiteTitle string
	// SiteURL is the public address, like https://unshorten.suspiciousbytes.com,
	// used for the canonical link. Empty leaves the link out.
	SiteURL string
	// TinylyticsSite is the tinylytics.app site ID. Empty turns analytics off.
	TinylyticsSite string
	TrustProxy     bool
	// csp is the Content-Security-Policy, which allows tinylytics when it's on
	csp       string
	templates *template.Template
	limiter   *rateLimiter
	// lookups limits how many lookups run at the same time
	lookups chan struct{}
	// lookup does the redirect lookup, replaceable in tests
	lookup func(ctx context.Context, url string) *redirects.Data
}

// pageData holds everything the template uses
type pageData struct {
	PageTitle      string
	SiteURL        string
	TinylyticsSite string
	URL            string
	Response       *redirects.Data
	FinalURL       string
	Error          string
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check that the server on PORT is healthy and exit")
	flag.Parse()

	// Load .env file if it exists
	godotenv.Load()

	port := getEnv("PORT", "8432")

	// Used by the Docker HEALTHCHECK, as the image has no curl or wget
	if *healthcheck {
		os.Exit(checkHealth(port))
	}

	c, err := newConfig()
	if err != nil {
		slog.Error("loading config", "error", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           c.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      lookupTimeout + 10*time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.Info("starting server", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server stopped", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down, waiting for running lookups")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), lookupTimeout+5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "error", err)
		os.Exit(1)
	}
	slog.Info("stopped")
}

// newConfig reads the settings from the environment
func newConfig() (*config, error) {
	perMinute, err := getEnvInt("RATE_LIMIT_PER_MINUTE", 10)
	if err != nil {
		return nil, err
	}
	burst, err := getEnvInt("RATE_LIMIT_BURST", 5)
	if err != nil {
		return nil, err
	}
	maxLookups, err := getEnvInt("MAX_CONCURRENT_LOOKUPS", 20)
	if err != nil {
		return nil, err
	}

	c := &config{
		SiteTitle:  getEnv("SITE_TITLE", "Unshortened"),
		SiteURL:    strings.TrimRight(getEnv("SITE_URL", ""), "/"),
		TrustProxy: getEnv("TRUST_PROXY", "false") == "true",
		lookups:    make(chan struct{}, max(1, maxLookups)),
		lookup: func(ctx context.Context, url string) *redirects.Data {
			return redirects.GetWithContext(ctx, url, redirects.Options{
				BlockPrivateIPs: true,
				Timeout:         hopTimeout,
			})
		},
	}
	c.TinylyticsSite = strings.TrimSpace(getEnv("TINYLYTICS_SITE", ""))
	if c.TinylyticsSite != "" && strings.Trim(c.TinylyticsSite, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
		return nil, errors.New("TINYLYTICS_SITE may only contain letters, digits, _ and -")
	}
	c.csp = contentSecurityPolicy(c.TinylyticsSite != "")

	if perMinute > 0 {
		c.limiter = newRateLimiter(float64(perMinute)/60, max(1, burst))
	}
	c.templates, err = template.New("").Funcs(template.FuncMap{
		"statusText": http.StatusText,
		"inc":        func(i int) int { return i + 1 },
		"tlsText": func(v string) string {
			if v == "" || v == "N/A" {
				return "none"
			}
			return v
		},
	}).ParseFS(files, "html/*.html")
	return c, err
}

// handler sets up the routes and middleware
func (c *config) handler() http.Handler {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // the embedded directory always exists
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", c.form)
	mux.HandleFunc("POST /{$}", c.formPost)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", noDirListing(http.FileServerFS(static))))

	// Rejects cross-site form posts, based on the Sec-Fetch-Site and Origin
	// headers that browsers send
	csrf := http.NewCrossOriginProtection()

	return securityHeaders(c.csp, c.logRequests(csrf.Handler(mux)))
}

func (c *config) form(w http.ResponseWriter, r *http.Request) {
	c.render(w, http.StatusOK, pageData{})
}

func (c *config) formPost(w http.ResponseWriter, r *http.Request) {
	// The form only has a URL field, so a small body is enough
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.render(w, http.StatusRequestEntityTooLarge, pageData{Error: "The request is too large."})
			return
		}
		c.render(w, http.StatusBadRequest, pageData{Error: "The form could not be read."})
		return
	}
	// PostFormValue ignores ?url= in the query string
	url := strings.TrimSpace(r.PostFormValue("url"))
	data := pageData{URL: url}

	if c.limiter != nil && !c.limiter.allow(c.clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		data.Error = "Too many lookups, please wait a minute and try again."
		c.render(w, http.StatusTooManyRequests, data)
		return
	}

	select {
	case c.lookups <- struct{}{}:
		defer func() { <-c.lookups }()
	default:
		w.Header().Set("Retry-After", "10")
		data.Error = "The service is busy, please try again in a few seconds."
		c.render(w, http.StatusServiceUnavailable, data)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	results := c.lookup(ctx, url)

	data.Response = results
	if results.Error {
		data.Error = results.ErrorMessage
	} else if final := results.Final(); final != nil {
		data.FinalURL = final.URL
	}
	c.render(w, http.StatusOK, data)
}

// render fills in the fields every page needs and renders the template.
// It renders into a buffer first, so a template error never sends half a page.
func (c *config) render(w http.ResponseWriter, status int, data pageData) {
	data.PageTitle = c.SiteTitle
	data.SiteURL = c.SiteURL
	data.TinylyticsSite = c.TinylyticsSite

	var buf bytes.Buffer
	if err := c.templates.ExecuteTemplate(&buf, "template_simple", data); err != nil {
		slog.Error("rendering template", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// clientIP returns the address of the visitor. Behind a reverse proxy that
// is the last address in X-Forwarded-For, which the proxy adds itself, so it
// can't be faked by the client.
func (c *config) clientIP(r *http.Request) string {
	if c.TrustProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// contentSecurityPolicy only allows the site's own files, plus the
// tinylytics script and the requests it sends when analytics is on
func contentSecurityPolicy(tinylytics bool) string {
	script, connect, img := "'self'", "'self'", "'self' data:"
	if tinylytics {
		script += " https://tinylytics.app"
		connect += " https://tinylytics.app"
		img += " https://tinylytics.app"
	}
	return "default-src 'self'; script-src " + script + "; connect-src " + connect +
		"; img-src " + img + "; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
}

// securityHeaders adds the security headers to every response
func securityHeaders(csp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// Only sent over HTTPS, as reported by the proxy in X-Forwarded-Proto
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// statusRecorder remembers the status code so it can be logged
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the real ResponseWriter
func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// logRequests logs every request with its status and duration
func (c *config) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.URL.Path == "/healthz" {
			return
		}
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
			"remote", c.clientIP(r),
		)
	})
}

// noDirListing returns 404 for directories instead of listing their files
func noDirListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// checkHealth asks the running server for /healthz and returns the exit code
func checkHealth(port string) int {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// Helper function to get environment variable with fallback.
func getEnv(key, fallback string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return fallback
}

func getEnvInt(key string, fallback int) (int, error) {
	value, exists := os.LookupEnv(key)
	if !exists || value == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.New(key + " must be a number")
	}
	return n, nil
}
