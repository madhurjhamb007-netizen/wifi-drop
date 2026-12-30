// Package server wires the Wi-Fi Drop HTTP interface: the embedded browser UI,
// token authentication, the JSON API and the shared-folder endpoints.
package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"wifi-drop/internal/auth"
	"wifi-drop/internal/storage"
)

const (
	// SessionCookieName is the HttpOnly cookie that carries an authenticated
	// browser session. Its value is an opaque session ID, never the access
	// token itself.
	SessionCookieName = "wifi_drop_session"

	// maxJSONBodyBytes bounds the tiny JSON bodies accepted by the API.
	maxJSONBodyBytes = 4 << 10

	// defaultTransferTimeout is how long a single upload or download may take.
	// Other requests are bounded by the http.Server timeouts instead.
	defaultTransferTimeout = 2 * time.Hour

	// contentSecurityPolicy only allows the embedded assets; there are no
	// inline scripts, no third-party origins and no framing.
	contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
		"connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
)

// Config describes everything a Server needs. All fields except Logger and
// TransferTimeout are required.
type Config struct {
	// Store is the shared directory files are served from and saved to.
	Store *storage.Store
	// Auth is the session token generated at start-up.
	Auth *auth.Token
	// Assets is the embedded frontend (index.html, style.css, app.js, favicon.svg).
	Assets fs.FS
	// MaxUploadBytes is the largest accepted upload, in bytes.
	MaxUploadBytes int64
	// Logger receives request and lifecycle events. It must never be given
	// the access token; the server only logs token-free details.
	Logger *slog.Logger
	// TransferTimeout bounds each individual upload or download. Defaults to
	// two hours when zero.
	TransferTimeout time.Duration
}

type staticAsset struct {
	contentType string
	data        []byte
}

// Server is the Wi-Fi Drop HTTP handler.
type Server struct {
	store           *storage.Store
	token           *auth.Token
	logger          *slog.Logger
	maxUploadBytes  int64
	transferTimeout time.Duration
	sessions        *sessionStore

	indexHTML []byte
	static    map[string]staticAsset

	mux     *http.ServeMux
	handler http.Handler
}

// New validates cfg, loads the embedded assets and returns a ready server.
func New(cfg Config) (*Server, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("server: storage is required")
	case cfg.Auth == nil:
		return nil, errors.New("server: auth token is required")
	case cfg.Assets == nil:
		return nil, errors.New("server: assets are required")
	case cfg.MaxUploadBytes <= 0:
		return nil, errors.New("server: max upload size must be positive")
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	timeout := cfg.TransferTimeout
	if timeout <= 0 {
		timeout = defaultTransferTimeout
	}

	s := &Server{
		store:           cfg.Store,
		token:           cfg.Auth,
		logger:          logger,
		maxUploadBytes:  cfg.MaxUploadBytes,
		transferTimeout: timeout,
		sessions:        newSessionStore(),
		static:          make(map[string]staticAsset, 4),
	}

	assets := []struct{ path, name, contentType string }{
		{"/", "index.html", "text/html; charset=utf-8"},
		{"/style.css", "style.css", "text/css; charset=utf-8"},
		{"/app.js", "app.js", "text/javascript; charset=utf-8"},
		{"/favicon.svg", "favicon.svg", "image/svg+xml"},
	}
	for _, asset := range assets {
		data, err := fs.ReadFile(cfg.Assets, asset.name)
		if err != nil {
			return nil, fmt.Errorf("server: load embedded asset %q: %w", asset.name, err)
		}
		s.static[asset.path] = staticAsset{contentType: asset.contentType, data: data}
	}
	s.indexHTML = s.static["/"].data

	s.routes()
	s.handler = s.recoverPanics(s.securityHeaders(s.accessLog(s.mux)))
	return s, nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// routes registers every endpoint. Go's ServeMux method patterns take care of
// HEAD, 405 Method Not Allowed and 404 responses.
func (s *Server) routes() {
	mux := http.NewServeMux()

	// Browser interface.
	mux.HandleFunc("GET /{$}", s.handleIndex)
	for _, path := range []string{"/style.css", "/app.js", "/favicon.svg"} {
		mux.HandleFunc("GET "+path, s.handleStatic(path))
	}

	// Session endpoints. Creating a session is the only API endpoint that
	// accepts a token in the request body; everything else requires an
	// authenticated session.
	mux.HandleFunc("GET /api/session", s.handleSessionStatus)
	mux.HandleFunc("POST /api/session", s.handleSessionCreate)
	mux.HandleFunc("POST /api/logout", s.requireAuth(s.handleLogout))

	// Protected file endpoints.
	mux.HandleFunc("GET /api/files", s.requireAuth(s.handleListFiles))
	mux.HandleFunc("POST /api/upload", s.requireAuth(s.handleUpload))
	mux.HandleFunc("GET /api/files/{name}", s.requireAuth(s.handleDownload))

	s.mux = mux
}

/* ---------- Static assets ---------- */

func (s *Server) handleStatic(path string) http.HandlerFunc {
	asset := s.static[path]
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", asset.contentType)
		http.ServeContent(w, r, path, time.Time{}, bytes.NewReader(asset.data))
	}
}

// handleIndex serves the app shell, and turns a valid "?token=..." link (the
// one encoded in the QR code) into a session cookie before redirecting to a
// clean URL so the token does not linger in the address bar.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("token") {
		if s.token.Valid(r.URL.Query().Get("token")) {
			if err := s.startSession(w); err != nil {
				s.logger.Error("creating session failed", "error", err)
				s.writeError(w, http.StatusInternalServerError, "internal_error", "The session could not be created. Please try again.")
				return
			}
			s.logger.Debug("session unlocked from link", "remote", remoteIP(r))
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.logger.Warn("unlock link rejected", "remote", remoteIP(r), "reason", "invalid token")
		http.Redirect(w, r, "/?error=invalid-token", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(s.indexHTML))
}

/* ---------- Middleware ---------- */

// securityHeaders adds defensive headers to every response, including errors.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Everything is dynamic or embedded and tiny; never cache it.
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// statusRecorder remembers the status code and body size for logging and
// panic recovery. Unwrap keeps http.ResponseController features (deadlines,
// flushing) working through the wrapper.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status != 0 {
		return
	}
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// accessLog logs one line per request. Query strings are deliberately never
// logged because the QR unlock URL carries the access token there.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"bytes", rec.bytes,
			"duration", time.Since(start).Round(time.Millisecond).String(),
			"remote", remoteIP(r),
		}
		switch {
		case rec.status >= 500:
			s.logger.Error("request failed", attrs...)
		case rec.status >= 400:
			s.logger.Warn("request rejected", attrs...)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			s.logger.Debug("request", attrs...)
		default:
			s.logger.Info("request", attrs...)
		}
	})
}

// recoverPanics turns a panicking handler into a generic 500 response instead
// of a dropped connection, without leaking internals to the client.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				// Deliberate abort by net/http or a handler: let it propagate.
				panic(v)
			}
			s.logger.Error("panic while handling request",
				"method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			if rec.status == 0 {
				s.writeError(rec, http.StatusInternalServerError, "internal_error", "Something went wrong on the computer. Please try again.")
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// remoteIP extracts the peer address without trusting proxy headers.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// isJSONContentType reports whether header is a JSON media type. Requiring
// JSON on state-changing endpoints blunts cross-site form attacks.
func isJSONContentType(header string) bool {
	mediaType, _, _ := strings.Cut(strings.ToLower(header), ";")
	return strings.TrimSpace(mediaType) == "application/json"
}
