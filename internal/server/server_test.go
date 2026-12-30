package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"wifi-drop/internal/auth"
	"wifi-drop/internal/storage"
	"wifi-drop/web"
)

const testMaxUpload = 1 << 20

/* ---------- Test harness ---------- */

type testEnv struct {
	t         *testing.T
	baseDir   string // parent of the shared directory; used for "outside" secrets
	store     *storage.Store
	token     *auth.Token
	maxUpload int64
	server    *httptest.Server
	client    *http.Client
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWithLimit(t, testMaxUpload)
}

func newTestEnvWithLimit(t *testing.T, maxUpload int64) *testEnv {
	t.Helper()
	baseDir := t.TempDir()
	store, err := storage.New(filepath.Join(baseDir, "shared"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	token, err := auth.Generate()
	if err != nil {
		t.Fatalf("auth.Generate() error = %v", err)
	}
	handler, err := New(Config{
		Store:          store,
		Auth:           token,
		Assets:         web.FS(),
		MaxUploadBytes: maxUpload,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("server.New() error = %v", err)
	}
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	return &testEnv{
		t:         t,
		baseDir:   baseDir,
		store:     store,
		token:     token,
		maxUpload: maxUpload,
		server:    ts,
		client: &http.Client{
			Timeout: 30 * time.Second,
			// Tests inspect redirects themselves instead of following them.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// request sends one request and returns the response together with its fully
// read body. The response body is already closed.
func (e *testEnv) request(method, target string, body io.Reader, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.server.URL+target, body)
	if err != nil {
		e.t.Fatalf("build request %s %s: %v", method, target, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read body of %s %s: %v", method, target, err)
	}
	return resp, data
}

func (e *testEnv) auth() map[string]string {
	return map[string]string{"Authorization": "Bearer " + e.token.String()}
}

func (e *testEnv) upload(name, content string, extra map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	return e.request(http.MethodPost, "/api/upload?name="+url.QueryEscape(name), strings.NewReader(content),
		mergeHeaders(e.auth(), map[string]string{"Content-Type": "application/octet-stream"}, extra))
}

func mergeHeaders(sets ...map[string]string) map[string]string {
	out := make(map[string]string)
	for _, set := range sets {
		for k, v := range set {
			out[k] = v
		}
	}
	return out
}

func cookieHeaders(sessionID string) map[string]string {
	return map[string]string{"Cookie": SessionCookieName + "=" + sessionID}
}

// login creates a browser session through the public API and returns its ID.
func (e *testEnv) login() string {
	e.t.Helper()
	resp, body := e.request(http.MethodPost, "/api/session", strings.NewReader(`{"token":"`+e.token.String()+`"}`),
		map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusNoContent {
		e.t.Fatalf("login status = %d, want 204; body: %s", resp.StatusCode, body)
	}
	return sessionCookieFrom(e.t, resp).Value
}

func sessionCookieFrom(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName {
			return c
		}
	}
	t.Fatalf("response has no %s cookie (Set-Cookie: %q)", SessionCookieName, resp.Header.Values("Set-Cookie"))
	return nil
}

func decodeObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("response is not a JSON object: %v\nbody: %s", err, data)
	}
	return m
}

func assertErrorResponse(t *testing.T, resp *http.Response, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d; body: %s", resp.StatusCode, wantStatus, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	m := decodeObject(t, body)
	if m["error"] != wantCode {
		t.Errorf("error code = %v, want %q; body: %s", m["error"], wantCode, body)
	}
	if msg, _ := m["message"].(string); msg == "" {
		t.Errorf("error response has no human-readable message: %s", body)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func listFiles(t *testing.T, env *testEnv, headers map[string]string) listResponse {
	t.Helper()
	resp, body := env.request(http.MethodGet, "/api/files", nil, headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/files status = %d, body: %s", resp.StatusCode, body)
	}
	var list listResponse
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode listing: %v\nbody: %s", err, body)
	}
	return list
}

/* ---------- Unauthenticated access ---------- */

func TestUnauthenticatedRequestsAreRejected(t *testing.T) {
	env := newTestEnv(t)
	if _, err := env.store.Save(strings.NewReader("private-content"), "existing.txt", testMaxUpload); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		method  string
		target  string
		body    io.Reader
		headers map[string]string
	}{
		{"list files", http.MethodGet, "/api/files", nil, nil},
		{"upload", http.MethodPost, "/api/upload?name=injected.txt", strings.NewReader("hello"), map[string]string{"Content-Type": "application/octet-stream"}},
		{"download", http.MethodGet, "/api/files/existing.txt", nil, nil},
		{"head download", http.MethodHead, "/api/files/existing.txt", nil, nil},
		{"logout", http.MethodPost, "/api/logout", strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"}},
		{"wrong bearer", http.MethodGet, "/api/files", nil, map[string]string{"Authorization": "Bearer not-the-token"}},
		{"same-length wrong bearer", http.MethodGet, "/api/files", nil, map[string]string{"Authorization": "Bearer " + strings.Repeat("A", len(env.token.String()))}},
		{"basic scheme", http.MethodGet, "/api/files", nil, map[string]string{"Authorization": "Basic " + env.token.String()}},
		{"bearer without value", http.MethodGet, "/api/files", nil, map[string]string{"Authorization": "Bearer"}},
		{"bearer empty value", http.MethodGet, "/api/files", nil, map[string]string{"Authorization": "Bearer "}},
		{"empty cookie", http.MethodGet, "/api/files", nil, map[string]string{"Cookie": SessionCookieName + "="}},
		{"wrong cookie", http.MethodGet, "/api/files", nil, map[string]string{"Cookie": SessionCookieName + "=nope"}},
		{"traversal attempt", http.MethodGet, "/api/files/..%2Fsecret.txt", nil, nil},
		{"upload missing name", http.MethodPost, "/api/upload", strings.NewReader("hello"), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := env.request(tt.method, tt.target, tt.body, tt.headers)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body: %s", resp.StatusCode, body)
			}
			if got := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
				t.Errorf("WWW-Authenticate = %q, want a Bearer challenge", got)
			}
			if tt.method == http.MethodHead {
				if len(body) != 0 {
					t.Errorf("HEAD response has a body: %q", body)
				}
				return
			}
			assertErrorResponse(t, resp, body, http.StatusUnauthorized, "unauthorized")
		})
	}

	// None of the rejected requests changed the shared folder.
	if got := dirNames(t, env.store.Root()); len(got) != 1 || got[0] != "existing.txt" {
		t.Fatalf("shared folder after rejected requests = %v, want [existing.txt]", got)
	}
}

func TestAuthenticationViaHeaderAndCookie(t *testing.T) {
	env := newTestEnv(t)
	token := env.token.String()

	// Browser cookies carry an opaque session ID, not the access token.
	loginResp, _ := env.request(http.MethodPost, "/api/session", strings.NewReader(`{"token":"`+token+`"}`),
		map[string]string{"Content-Type": "application/json"})
	sessionID := sessionCookieFrom(t, loginResp).Value
	if sessionID == "" || sessionID == token {
		t.Fatalf("session cookie value = %q, want an opaque session ID", sessionID)
	}

	tests := []struct {
		name     string
		headers  map[string]string
		wantAuth bool
	}{
		{"valid bearer", map[string]string{"Authorization": "Bearer " + token}, true},
		{"lowercase scheme", map[string]string{"Authorization": "bearer " + token}, true},
		{"mixed case scheme and extra spaces", map[string]string{"Authorization": "BeArEr   " + token + "  "}, true},
		{"valid session cookie", cookieHeaders(sessionID), true},
		{"session cookie among others", map[string]string{"Cookie": "theme=dark; " + SessionCookieName + "=" + sessionID + "; lang=en"}, true},
		{"access token as cookie value is not a session", cookieHeaders(token), false},
		{"bad header with good cookie", mergeHeaders(map[string]string{"Authorization": "Bearer wrong"}, cookieHeaders(sessionID)), false},
		{"non-bearer header with good cookie", mergeHeaders(map[string]string{"Authorization": "Basic " + token}, cookieHeaders(sessionID)), false},
		{"good header with bad cookie", mergeHeaders(map[string]string{"Authorization": "Bearer " + token}, cookieHeaders("wrong")), true},
		{"no credentials", nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := env.request(http.MethodGet, "/api/files", nil, tt.headers)
			if tt.wantAuth {
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("GET /api/files status = %d, want 200; body: %s", resp.StatusCode, body)
				}
				if list := listFiles(t, env, tt.headers); len(list.Files) != 0 || list.MaxUploadBytes != env.maxUpload {
					t.Fatalf("unexpected listing: %+v", list)
				}
			} else {
				assertErrorResponse(t, resp, body, http.StatusUnauthorized, "unauthorized")
			}

			resp, body = env.request(http.MethodGet, "/api/session", nil, tt.headers)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /api/session status = %d, want 200; body: %s", resp.StatusCode, body)
			}
			m := decodeObject(t, body)
			if m["authenticated"] != tt.wantAuth {
				t.Errorf("authenticated = %v, want %v", m["authenticated"], tt.wantAuth)
			}
		})
	}
}

/* ---------- Sessions ---------- */

func TestSessionLifecycle(t *testing.T) {
	env := newTestEnv(t)
	token := env.token.String()

	// No session yet.
	resp, body := env.request(http.MethodGet, "/api/session", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/session status = %d; body: %s", resp.StatusCode, body)
	}
	if m := decodeObject(t, body); m["authenticated"] != false {
		t.Fatalf("authenticated = %v before login, want false", m["authenticated"])
	}
	resp, body = env.request(http.MethodGet, "/api/files", nil, nil)
	assertErrorResponse(t, resp, body, http.StatusUnauthorized, "unauthorized")

	// A wrong token must not create a session.
	resp, body = env.request(http.MethodPost, "/api/session", strings.NewReader(`{"token":"definitely-wrong"}`),
		map[string]string{"Content-Type": "application/json"})
	assertErrorResponse(t, resp, body, http.StatusUnauthorized, "invalid_token")
	if len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("failed login set a cookie: %q", resp.Header.Values("Set-Cookie"))
	}

	// A valid token creates an HttpOnly, SameSite=Strict session cookie.
	resp, body = env.request(http.MethodPost, "/api/session", strings.NewReader(`{"token":"`+token+`"}`),
		map[string]string{"Content-Type": "Application/JSON; charset=utf-8"})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("login status = %d, want 204; body: %s", resp.StatusCode, body)
	}
	if len(body) != 0 {
		t.Errorf("login response body = %q, want empty", body)
	}
	cookie := sessionCookieFrom(t, resp)
	if cookie.Value == "" || cookie.Value == token {
		t.Errorf("session cookie value = %q, want a random session ID distinct from the access token", cookie.Value)
	}
	if cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie attributes = path:%q httpOnly:%v sameSite:%v, want /, true, Strict", cookie.Path, cookie.HttpOnly, cookie.SameSite)
	}
	if cookie.Secure {
		t.Error("cookie has Secure set, which cannot work over plain HTTP on a LAN")
	}
	if cookie.MaxAge != 0 || !cookie.Expires.IsZero() {
		t.Errorf("cookie persists beyond the browser session: MaxAge=%d Expires=%v", cookie.MaxAge, cookie.Expires)
	}

	// The cookie authenticates the API.
	withCookie := cookieHeaders(cookie.Value)
	if m := decodeObject(t, mustOK(t, env, http.MethodGet, "/api/session", withCookie)); m["authenticated"] != true {
		t.Errorf("authenticated = %v with valid cookie, want true", m["authenticated"])
	}
	_ = listFiles(t, env, withCookie)

	// A second browser gets its own session; logging out one leaves the other
	// untouched.
	otherResp, _ := env.request(http.MethodPost, "/api/session", strings.NewReader(`{"token":"`+token+`"}`),
		map[string]string{"Content-Type": "application/json"})
	otherCookie := sessionCookieFrom(t, otherResp)
	if otherCookie.Value == cookie.Value {
		t.Fatal("two logins received the same session ID")
	}
	otherHeaders := cookieHeaders(otherCookie.Value)

	// Logout requires a JSON content type and does not revoke the session
	// when the request is rejected.
	resp, body = env.request(http.MethodPost, "/api/logout", strings.NewReader("{}"),
		mergeHeaders(withCookie, map[string]string{"Content-Type": "text/plain"}))
	assertErrorResponse(t, resp, body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	_ = listFiles(t, env, withCookie)

	// Logging out revokes this session and clears the cookie.
	resp, body = env.request(http.MethodPost, "/api/logout", strings.NewReader("{}"),
		mergeHeaders(withCookie, map[string]string{"Content-Type": "application/json"}))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204; body: %s", resp.StatusCode, body)
	}
	cleared := sessionCookieFrom(t, resp)
	if cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Errorf("logout cookie = value:%q maxAge:%d, want an expiring empty cookie", cleared.Value, cleared.MaxAge)
	}
	resp, body = env.request(http.MethodGet, "/api/files", nil, withCookie)
	assertErrorResponse(t, resp, body, http.StatusUnauthorized, "unauthorized")
	_ = listFiles(t, env, otherHeaders)
	// The access token itself is not a session cookie and never was.
	resp, body = env.request(http.MethodGet, "/api/files", nil, cookieHeaders(token))
	assertErrorResponse(t, resp, body, http.StatusUnauthorized, "unauthorized")

	// Logout requires an authenticated caller.
	resp, body = env.request(http.MethodPost, "/api/logout", strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"})
	assertErrorResponse(t, resp, body, http.StatusUnauthorized, "unauthorized")

	// Malformed login requests fail cleanly with useful status codes.
	bad := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantCode    string
	}{
		{"missing content type", "", `{"token":"x"}`, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"form content type", "application/x-www-form-urlencoded", `token=x`, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"text content type", "text/plain", `{"token":"x"}`, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"empty body", "application/json", ``, http.StatusBadRequest, "invalid_json"},
		{"malformed json", "application/json", `{"token":`, http.StatusBadRequest, "invalid_json"},
		{"wrong field type", "application/json", `{"token":123}`, http.StatusBadRequest, "invalid_json"},
		{"unknown field", "application/json", `{"token":"x","admin":true}`, http.StatusBadRequest, "invalid_json"},
		{"trailing json", "application/json", `{"token":"x"}{"token":"y"}`, http.StatusBadRequest, "invalid_json"},
		{"json array", "application/json", `["token"]`, http.StatusBadRequest, "invalid_json"},
		{"missing token field", "application/json", `{}`, http.StatusUnauthorized, "invalid_token"},
		{"null token", "application/json", `{"token":null}`, http.StatusUnauthorized, "invalid_token"},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			headers := map[string]string{}
			if tt.contentType != "" {
				headers["Content-Type"] = tt.contentType
			}
			resp, body := env.request(http.MethodPost, "/api/session", strings.NewReader(tt.body), headers)
			assertErrorResponse(t, resp, body, tt.wantStatus, tt.wantCode)
			if len(resp.Header.Values("Set-Cookie")) != 0 {
				t.Errorf("failed login set a cookie: %q", resp.Header.Values("Set-Cookie"))
			}
		})
	}

	// Oversized login bodies are cut off before they are parsed.
	huge := `{"token":"` + strings.Repeat("A", 5000) + `"}`
	resp, body = env.request(http.MethodPost, "/api/session", strings.NewReader(huge), map[string]string{"Content-Type": "application/json"})
	assertErrorResponse(t, resp, body, http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestQRCodeLinkSignsBrowserIn(t *testing.T) {
	env := newTestEnv(t)
	token := env.token.String()

	// A valid token in the URL sets the session cookie and redirects to "/".
	resp, body := env.request(http.MethodGet, "/?token="+url.QueryEscape(token), nil, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body: %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Errorf("Location = %q, want /", loc)
	}
	if bytes.Contains(body, []byte(token)) {
		t.Error("redirect body contains the access token")
	}
	cookie := sessionCookieFrom(t, resp)
	if cookie.Value == "" || cookie.Value == token {
		t.Errorf("QR login cookie value = %q, want an opaque session ID distinct from the token", cookie.Value)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("QR login cookie is not the expected strict HttpOnly session cookie")
	}
	if m := decodeObject(t, mustOK(t, env, http.MethodGet, "/api/session", cookieHeaders(cookie.Value))); m["authenticated"] != true {
		t.Errorf("authenticated = %v after QR login, want true", m["authenticated"])
	}
	listFiles(t, env, cookieHeaders(cookie.Value))

	// Invalid or missing tokens are sent back to the lock screen.
	longWrong := strings.Repeat("A", len(token))
	for _, target := range []string{"/?token=wrong", "/?token=", "/?token=" + longWrong} {
		resp, body := env.request(http.MethodGet, target, nil, nil)
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("GET %s status = %d, want 303", target, resp.StatusCode)
		}
		if loc := resp.Header.Get("Location"); loc != "/?error=invalid-token" {
			t.Errorf("GET %s Location = %q, want /?error=invalid-token", target, loc)
		}
		if len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("GET %s set a cookie for an invalid token", target)
		}
		if bytes.Contains(body, []byte(token)) {
			t.Errorf("GET %s response leaks the real token", target)
		}
	}

	// Plain visits serve the app shell without granting a session.
	for _, target := range []string{"/", "/?error=invalid-token", "/?error=anything"} {
		resp, body := env.request(http.MethodGet, target, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", target, resp.StatusCode)
		}
		if len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("GET %s unexpectedly set a cookie", target)
		}
		if !bytes.Contains(body, []byte("Unlock this session")) {
			t.Errorf("GET %s did not serve the lock screen shell", target)
		}
	}
}

func mustOK(t *testing.T, env *testEnv, method, target string, headers map[string]string) []byte {
	t.Helper()
	resp, body := env.request(method, target, nil, headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s status = %d, want 200; body: %s", method, target, resp.StatusCode, body)
	}
	return body
}

/* ---------- Frontend and headers ---------- */

func TestFrontendIsServedFromEmbeddedAssets(t *testing.T) {
	env := newTestEnv(t)

	tests := []struct {
		path        string
		contentType string
		contains    string
	}{
		{"/", "text/html", "Unlock this session"},
		{"/", "text/html", "/app.js"},
		{"/", "text/html", "/style.css"},
		{"/style.css", "text/css", "--primary"},
		{"/app.js", "text/javascript", "use strict"},
		{"/favicon.svg", "image/svg+xml", "<svg"},
	}
	for _, tt := range tests {
		resp, body := env.request(http.MethodGet, tt.path, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", tt.path, resp.StatusCode)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, tt.contentType) {
			t.Errorf("GET %s Content-Type = %q, want prefix %q", tt.path, ct, tt.contentType)
		}
		if !bytes.Contains(body, []byte(tt.contains)) {
			t.Errorf("GET %s body does not contain %q", tt.path, tt.contains)
		}
		if cache := resp.Header.Get("Cache-Control"); cache != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", tt.path, cache)
		}
	}

	// HEAD is supported for static assets.
	resp, body := env.request(http.MethodHead, "/style.css", nil, nil)
	if resp.StatusCode != http.StatusOK || len(body) != 0 {
		t.Errorf("HEAD /style.css = status %d, body length %d; want 200 and empty body", resp.StatusCode, len(body))
	}

	// Unknown paths and traversal attempts never expose files.
	paths := []string{
		"/nope", "/index.html", "/web/index.html", "/api", "/api/", "/api/files/",
		"/shared/", "/go.mod", "/..%2f..%2fgo.mod", "/%2e%2e/%2e%2e/go.mod",
		"/style.css/extra", "/api/session/extra",
	}
	for _, path := range paths {
		resp, body := env.request(http.MethodGet, path, nil, env.auth())
		if resp.StatusCode == http.StatusOK {
			t.Errorf("GET %s unexpectedly returned 200", path)
		}
		if bytes.Contains(body, []byte("module wifi-drop")) || bytes.Contains(body, []byte("require (")) {
			t.Errorf("GET %s leaked Go module files", path)
		}
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	env := newTestEnv(t)
	if _, err := env.store.Save(strings.NewReader("content"), "file.txt", testMaxUpload); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		target  string
		headers map[string]string
	}{
		{"index", "/", nil},
		{"static asset", "/app.js", nil},
		{"unauthorized api", "/api/files", nil},
		{"authorized api", "/api/files", env.auth()},
		{"missing download", "/api/files/missing.txt", env.auth()},
		{"unknown path", "/does-not-exist", nil},
		{"bad upload name", "/api/upload?name=..%2Fescape", env.auth()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := env.request(http.MethodGet, tc.target, nil, tc.headers)
			header := resp.Header
			checks := map[string]string{
				"Content-Security-Policy":      contentSecurityPolicy,
				"X-Content-Type-Options":       "nosniff",
				"X-Frame-Options":              "DENY",
				"Referrer-Policy":              "no-referrer",
				"Cross-Origin-Resource-Policy": "same-origin",
				"Cache-Control":                "no-store",
			}
			for name, want := range checks {
				if got := header.Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			if header.Get("Permissions-Policy") == "" {
				t.Error("Permissions-Policy header is missing")
			}
		})
	}
}

/* ---------- Upload, listing, download ---------- */

func TestUploadListAndDownloadRoundTrip(t *testing.T) {
	env := newTestEnv(t)
	const content = "Hello from the test suite!\nSecond line.\n"

	// Upload a file with a space in its name.
	resp, body := env.upload("hello world.txt", content, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload status = %d, want 201; body: %s", resp.StatusCode, body)
	}
	var up uploadResponse
	if err := json.Unmarshal(body, &up); err != nil {
		t.Fatalf("decode upload response: %v\nbody: %s", err, body)
	}
	if up.File.Name != "hello world.txt" || up.File.Size != int64(len(content)) || up.File.Modified.IsZero() {
		t.Errorf("upload response file = %+v", up.File)
	}
	if up.Renamed || up.OriginalName != "hello world.txt" {
		t.Errorf("upload response renamed/originalName = %v/%q, want false/hello world.txt", up.Renamed, up.OriginalName)
	}
	if loc := resp.Header.Get("Location"); loc != "/api/files/hello%20world.txt" {
		t.Errorf("Location = %q, want /api/files/hello%%20world.txt", loc)
	}
	onDisk, err := os.ReadFile(filepath.Join(env.store.Root(), "hello world.txt"))
	if err != nil || string(onDisk) != content {
		t.Fatalf("file on disk = %q, err = %v", onDisk, err)
	}

	// Unicode names and empty files are supported.
	resp, body = env.upload("résumé 2026.pdf", "%PDF-1.7 fake", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("unicode upload status = %d; body: %s", resp.StatusCode, body)
	}
	up = uploadResponse{}
	_ = json.Unmarshal(body, &up)
	if up.File.Name != "résumé 2026.pdf" {
		t.Errorf("unicode upload saved as %q", up.File.Name)
	}
	resp, body = env.upload("empty.bin", "", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("empty upload status = %d; body: %s", resp.StatusCode, body)
	}
	up = uploadResponse{}
	_ = json.Unmarshal(body, &up)
	if up.File.Size != 0 {
		t.Errorf("empty upload size = %d, want 0", up.File.Size)
	}

	// Fix modification times so the newest-first ordering is deterministic.
	now := time.Now().Truncate(time.Second)
	for name, age := range map[string]time.Duration{
		"hello world.txt": 2 * time.Hour,
		"résumé 2026.pdf": time.Hour,
		"empty.bin":       0,
	} {
		stamp := now.Add(-age)
		if err := os.Chtimes(filepath.Join(env.store.Root(), name), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	// Listing is newest first and reports sizes and limits.
	list := listFiles(t, env, env.auth())
	if list.MaxUploadBytes != env.maxUpload {
		t.Errorf("maxUploadBytes = %d, want %d", list.MaxUploadBytes, env.maxUpload)
	}
	wantOrder := []string{"empty.bin", "résumé 2026.pdf", "hello world.txt"}
	if len(list.Files) != len(wantOrder) {
		t.Fatalf("listed %d files, want %d: %+v", len(list.Files), len(wantOrder), list.Files)
	}
	for i, name := range wantOrder {
		if list.Files[i].Name != name {
			t.Errorf("files[%d].Name = %q, want %q", i, list.Files[i].Name, name)
		}
	}
	if list.Files[2].Size != int64(len(content)) {
		t.Errorf("listed size = %d, want %d", list.Files[2].Size, len(content))
	}

	// Download with a bearer token.
	resp, body = env.request(http.MethodGet, "/api/files/hello%20world.txt", nil, env.auth())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	if string(body) != content {
		t.Errorf("downloaded body = %q, want %q", body, content)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("Content-Type = %q, want application/octet-stream", ct)
	}
	if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(content)) {
		t.Errorf("Content-Length = %q, want %d", cl, len(content))
	}
	if ar := resp.Header.Get("Accept-Ranges"); ar != "bytes" {
		t.Errorf("Accept-Ranges = %q, want bytes", ar)
	}
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || mediaType != "attachment" || params["filename"] != "hello world.txt" {
		t.Errorf("Content-Disposition = %q (parsed %q %v, err %v), want attachment filename \"hello world.txt\"", resp.Header.Get("Content-Disposition"), mediaType, params, err)
	}

	// Download with the session cookie, as the browser does.
	resp, body = env.request(http.MethodGet, "/api/files/hello%20world.txt", nil, cookieHeaders(env.login()))
	if resp.StatusCode != http.StatusOK || string(body) != content {
		t.Errorf("cookie download: status %d, body %q", resp.StatusCode, body)
	}

	// Unicode file name, encoded as the browser would.
	resp, body = env.request(http.MethodGet, "/api/files/"+url.PathEscape("résumé 2026.pdf"), nil, env.auth())
	if resp.StatusCode != http.StatusOK || string(body) != "%PDF-1.7 fake" {
		t.Fatalf("unicode download: status %d, body %q", resp.StatusCode, body)
	}
	mediaType, params, err = mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || mediaType != "attachment" || params["filename"] != "résumé 2026.pdf" {
		t.Errorf("unicode Content-Disposition = %q (parsed %q %v, err %v)", resp.Header.Get("Content-Disposition"), mediaType, params, err)
	}

	// Empty file.
	resp, body = env.request(http.MethodGet, "/api/files/empty.bin", nil, env.auth())
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Content-Length") != "0" {
		t.Errorf("empty download: status %d, body len %d, Content-Length %q", resp.StatusCode, len(body), resp.Header.Get("Content-Length"))
	}

	// HEAD reports the headers without a body.
	resp, body = env.request(http.MethodHead, "/api/files/hello%20world.txt", nil, env.auth())
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Content-Length") != strconv.Itoa(len(content)) {
		t.Errorf("HEAD download: status %d, body len %d, Content-Length %q", resp.StatusCode, len(body), resp.Header.Get("Content-Length"))
	}

	// Range requests are served by http.ServeContent.
	resp, body = env.request(http.MethodGet, "/api/files/hello%20world.txt", nil,
		mergeHeaders(env.auth(), map[string]string{"Range": "bytes=0-4"}))
	if resp.StatusCode != http.StatusPartialContent || string(body) != "Hello" {
		t.Errorf("range download: status %d, body %q; want 206 and \"Hello\"", resp.StatusCode, body)
	}
	if want := fmt.Sprintf("bytes 0-4/%d", len(content)); resp.Header.Get("Content-Range") != want {
		t.Errorf("Content-Range = %q, want %q", resp.Header.Get("Content-Range"), want)
	}
	resp, _ = env.request(http.MethodGet, "/api/files/hello%20world.txt", nil,
		mergeHeaders(env.auth(), map[string]string{"Range": "bytes=9999-10000"}))
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("unsatisfiable range status = %d, want 416", resp.StatusCode)
	}

	// Missing and invalid names are reported as JSON errors.
	resp, body = env.request(http.MethodGet, "/api/files/missing.txt", nil, env.auth())
	assertErrorResponse(t, resp, body, http.StatusNotFound, "not_found")
	resp, body = env.request(http.MethodGet, "/api/files/not%20there%20either.bin", nil, env.auth())
	assertErrorResponse(t, resp, body, http.StatusNotFound, "not_found")
}

func TestEmptySharedDirectoryListing(t *testing.T) {
	env := newTestEnv(t)

	resp, body := env.request(http.MethodGet, "/api/files", nil, env.auth())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte(`"files":[]`)) {
		t.Errorf("empty listing should encode files as [], got: %s", body)
	}
	var list listResponse
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if list.Files == nil || len(list.Files) != 0 {
		t.Errorf("files = %#v, want an empty, non-nil slice", list.Files)
	}
	if list.MaxUploadBytes != env.maxUpload {
		t.Errorf("maxUploadBytes = %d, want %d", list.MaxUploadBytes, env.maxUpload)
	}
}

func TestUploadNeverOverwritesExistingFiles(t *testing.T) {
	env := newTestEnv(t)

	first, body := env.upload("report.txt", "first version", nil)
	if first.StatusCode != http.StatusCreated {
		t.Fatalf("first upload status = %d; body: %s", first.StatusCode, body)
	}

	second, body := env.upload("report.txt", "second version", nil)
	if second.StatusCode != http.StatusCreated {
		t.Fatalf("second upload status = %d; body: %s", second.StatusCode, body)
	}
	var up uploadResponse
	if err := json.Unmarshal(body, &up); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if up.File.Name != "report (1).txt" || !up.Renamed || up.OriginalName != "report.txt" {
		t.Errorf("second upload = %+v, want report (1).txt renamed from report.txt", up)
	}
	loc := second.Header.Get("Location")
	resp, data := env.request(http.MethodGet, loc, nil, env.auth())
	if resp.StatusCode != http.StatusOK || string(data) != "second version" {
		t.Errorf("download of renamed file: status %d, body %q", resp.StatusCode, data)
	}

	third, body := env.upload("report.txt", "third version", nil)
	if third.StatusCode != http.StatusCreated {
		t.Fatalf("third upload status = %d; body: %s", third.StatusCode, body)
	}
	up = uploadResponse{}
	_ = json.Unmarshal(body, &up)
	if up.File.Name != "report (2).txt" || !up.Renamed {
		t.Errorf("third upload saved as %+v, want report (2).txt", up)
	}

	// A file whose natural numbered name is taken gets the next number.
	fourth, body := env.upload("report (1).txt", "explicit name", nil)
	if fourth.StatusCode != http.StatusCreated {
		t.Fatalf("fourth upload status = %d; body: %s", fourth.StatusCode, body)
	}
	up = uploadResponse{}
	_ = json.Unmarshal(body, &up)
	if up.File.Name != "report (1) (1).txt" || !up.Renamed {
		t.Errorf("fourth upload saved as %+v, want report (1) (1).txt", up)
	}

	// The original is untouched.
	if got, err := os.ReadFile(filepath.Join(env.store.Root(), "report.txt")); err != nil || string(got) != "first version" {
		t.Errorf("original file = %q, err = %v; want \"first version\"", got, err)
	}

	// Multi-part extensions are handled sensibly.
	if resp, _ := env.upload("archive.tar.gz", "one", nil); resp.StatusCode != http.StatusCreated {
		t.Fatalf("archive upload failed: %d", resp.StatusCode)
	}
	fifth, body := env.upload("archive.tar.gz", "two", nil)
	up = uploadResponse{}
	_ = json.Unmarshal(body, &up)
	if fifth.StatusCode != http.StatusCreated || up.File.Name != "archive.tar (1).gz" {
		t.Errorf("duplicate archive saved as %q (status %d), want archive.tar (1).gz", up.File.Name, fifth.StatusCode)
	}

	list := listFiles(t, env, env.auth())
	if len(list.Files) != 6 {
		t.Fatalf("listed %d files, want 6: %+v", len(list.Files), list.Files)
	}
}

func TestUploadRejectsInvalidNames(t *testing.T) {
	env := newTestEnv(t)

	invalid := []string{
		"..",
		".",
		"../escape.txt",
		"..\\escape.txt",
		"sub/dir.txt",
		"sub\\dir.txt",
		"/etc/passwd",
		".hidden",
		".wifi-drop-upload-forged.part",
		"CON",
		"con.txt",
		"PRN",
		"AUX.tar.gz",
		"NUL",
		"COM1",
		"com9.log",
		"LPT1",
		"lpt9.txt",
		"trailing.",
		"trailing ",
		"bad\x00name",
		"line\nbreak",
		"tab\tname",
		"del\x7fchar",
		`less<than`,
		"greater>than",
		"colon:name",
		`quote"name`,
		"pipe|name",
		"question?name",
		"star*name",
		strings.Repeat("x", storage.MaxNameBytes+1),
		strings.Repeat("é", storage.MaxNameBytes), // 180 runes but 360 bytes
		"\xff\xfe",
	}

	for _, name := range invalid {
		resp, body := env.upload(name, "payload", nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("upload %q: status = %d, want 400; body: %s", name, resp.StatusCode, body)
			continue
		}
		m := decodeObject(t, body)
		if m["error"] != "invalid_name" {
			t.Errorf("upload %q: error = %v, want invalid_name", name, m["error"])
		}
		msg, _ := m["message"].(string)
		if !strings.HasPrefix(msg, "Invalid file name: ") || len(msg) <= len("Invalid file name: ") {
			t.Errorf("upload %q: message = %q, want a specific reason", name, msg)
		}
	}

	// Missing and empty name parameters are rejected as missing.
	for _, target := range []string{"/api/upload", "/api/upload?name=", "/api/upload?other=value"} {
		resp, body := env.request(http.MethodPost, target, strings.NewReader("payload"),
			mergeHeaders(env.auth(), map[string]string{"Content-Type": "application/octet-stream"}))
		assertErrorResponse(t, resp, body, http.StatusBadRequest, "missing_name")
	}

	// Nothing was written, inside or outside the shared folder.
	if got := dirNames(t, env.store.Root()); len(got) != 0 {
		t.Fatalf("shared folder contains %v after rejected uploads, want empty", got)
	}
	if _, err := os.Stat(filepath.Join(env.baseDir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("an upload escaped the shared folder: %v", err)
	}

	// Unusual but legitimate names are accepted.
	for _, name := range []string{"file..txt", "UPPER.TXT", "file (1).txt", "émoji-😀.png", "a..b", "..leading-dots"} {
		resp, body := env.upload(name, "ok", nil)
		if name == "..leading-dots" {
			// Rejected: names may not start with a dot.
			assertErrorResponse(t, resp, body, http.StatusBadRequest, "invalid_name")
			continue
		}
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("upload %q: status = %d, want 201; body: %s", name, resp.StatusCode, body)
		}
	}
}

func TestUploadEnforcesMaximumSize(t *testing.T) {
	const limit = 10
	env := newTestEnvWithLimit(t, limit)
	noTempFiles := func(step string) {
		t.Helper()
		for _, name := range dirNames(t, env.store.Root()) {
			if strings.HasPrefix(name, ".wifi-drop-upload-") {
				t.Errorf("%s: temporary upload file %q was left behind", step, name)
			}
		}
	}

	// Exactly at the limit succeeds.
	resp, body := env.upload("exact.bin", strings.Repeat("a", limit), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload at limit: status = %d, want 201; body: %s", resp.StatusCode, body)
	}
	noTempFiles("at limit")

	// One byte over, with a declared Content-Length, is rejected up front.
	resp, body = env.upload("over-declared.bin", strings.Repeat("b", limit+1), nil)
	assertErrorResponse(t, resp, body, http.StatusRequestEntityTooLarge, "file_too_large")
	if msg, _ := decodeObject(t, body)["message"].(string); !strings.Contains(msg, "10 B") {
		t.Errorf("413 message = %q, want it to state the 10 B limit", msg)
	}
	noTempFiles("declared oversize")

	// One byte over with an unknown (chunked) length is caught while streaming.
	chunked := func(name string, size int) (*http.Response, []byte) {
		body := io.NopCloser(io.LimitReader(zeroReader{}, int64(size)))
		return env.request(http.MethodPost, "/api/upload?name="+url.QueryEscape(name), body,
			mergeHeaders(env.auth(), map[string]string{"Content-Type": "application/octet-stream"}))
	}
	if resp, _ := chunked("chunked-exact.bin", limit); resp.StatusCode != http.StatusCreated {
		t.Fatalf("chunked upload at limit: status = %d, want 201", resp.StatusCode)
	}
	resp, body = chunked("chunked-over.bin", limit+1)
	assertErrorResponse(t, resp, body, http.StatusRequestEntityTooLarge, "file_too_large")
	noTempFiles("chunked oversize")

	// A much larger chunked body is cut off at the limit, not buffered.
	resp, body = chunked("chunked-huge.bin", 8<<20)
	assertErrorResponse(t, resp, body, http.StatusRequestEntityTooLarge, "file_too_large")
	noTempFiles("chunked huge")

	// An empty upload is valid.
	resp, body = env.upload("zero.bin", "", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("empty upload: status = %d, want 201; body: %s", resp.StatusCode, body)
	}

	// Only the successful files exist.
	want := []string{"chunked-exact.bin", "exact.bin", "zero.bin"}
	if got := dirNames(t, env.store.Root()); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("shared folder = %v, want %v", got, want)
	}
}

/* A zero-valued reader that never ends, used to stream very large bodies. */
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	return len(p), nil
}

/* ---------- Isolation and traversal ---------- */

func TestSharedFolderIsolation(t *testing.T) {
	env := newTestEnv(t)
	const secret = "TOP-SECRET-OUTSIDE-THE-SHARED-FOLDER"

	// A secret outside the shared folder, a valid public file, and several
	// things inside the folder that must never be exposed.
	secretPath := filepath.Join(env.baseDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Save(strings.NewReader("public data"), "public.txt", testMaxUpload); err != nil {
		t.Fatal(err)
	}
	root := env.store.Root()
	if err := os.Mkdir(filepath.Join(root, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "subdir", "nested.txt"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".wifi-drop-upload-forged.part"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".hidden"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	haveSymlinks := true
	if err := os.Symlink(secretPath, filepath.Join(root, "leak.txt")); err != nil {
		haveSymlinks = false
		t.Logf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(secretPath, filepath.Join(root, "leak-noext")); err != nil {
		haveSymlinks = false
	}

	// The listing shows only the plain public file.
	list := listFiles(t, env, env.auth())
	if len(list.Files) != 1 || list.Files[0].Name != "public.txt" {
		t.Fatalf("listing = %+v, want only public.txt", list.Files)
	}

	// Every one of these must be refused without revealing the secret.
	targets := []string{
		"/api/files/..%2Fsecret.txt",
		"/api/files/..%2F..%2Fsecret.txt",
		"/api/files/%2e%2e%2fsecret.txt",
		"/api/files/%2E%2E%2Fsecret.txt",
		"/api/files/..%5Csecret.txt",
		"/api/files/..%252Fsecret.txt",
		"/api/files/..",
		"/api/files/%2e%2e",
		"/api/files/.",
		"/api/files/subdir",
		"/api/files/subdir%2Fnested.txt",
		"/api/files/subdir%5Cnested.txt",
		"/api/files/.hidden",
		"/api/files/.wifi-drop-upload-forged.part",
		"/api/files/%2e%68idden",
		"/api/files/secret.txt",
		"/api/files//etc/passwd",
		"/api/files/%2Fetc%2Fpasswd",
	}
	if haveSymlinks {
		targets = append(targets, "/api/files/leak.txt", "/api/files/leak-noext")
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			resp, body := env.request(http.MethodGet, target, nil, env.auth())
			if resp.StatusCode == http.StatusOK {
				t.Fatalf("GET %s returned 200; body: %s", target, body)
			}
			// Ended either in a JSON error (400/404), or in ServeMux's path
			// cleaning redirect (which only ever leads to a 404 here).
			switch resp.StatusCode {
			case http.StatusBadRequest, http.StatusNotFound,
				http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			default:
				t.Errorf("GET %s status = %d, want 400, 404 or a path-cleaning redirect", target, resp.StatusCode)
			}
			if bytes.Contains(body, []byte(secret)) || bytes.Contains(body, []byte("nested")) {
				t.Errorf("GET %s leaked protected content: %s", target, body)
			}
			if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/octet-stream") {
				t.Errorf("GET %s returned file bytes", target)
			}
		})
	}

	// The legitimate file still downloads.
	resp, body := env.request(http.MethodGet, "/api/files/public.txt", nil, env.auth())
	if resp.StatusCode != http.StatusOK || string(body) != "public data" {
		t.Fatalf("download of public.txt: status %d, body %q", resp.StatusCode, body)
	}

	// A symlink placed in the shared folder after start-up is not served
	// either way, because Open refuses non-regular files.
	if haveSymlinks {
		if _, _, err := env.store.Open("leak.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("Open(symlink) error = %v, want ErrNotFound", err)
		}
	}
}

/* ---------- Concurrency ---------- */

func TestConcurrentUploadsListingsAndDownloads(t *testing.T) {
	env := newTestEnv(t)
	const workers = 12

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		sameNames = make(map[string]string) // final name -> content
		problems  []string
	)
	start := make(chan struct{})

	record := func(format string, args ...any) {
		mu.Lock()
		problems = append(problems, fmt.Sprintf(format, args...))
		mu.Unlock()
	}

	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			uniqueName := fmt.Sprintf("unique-%02d.bin", i)
			uniqueContent := fmt.Sprintf("unique-payload-%02d", i)
			sharedContent := fmt.Sprintf("shared-payload-%02d", i)

			check := func(step string, resp *http.Response, body []byte, wantStatus int) bool {
				if resp.StatusCode != wantStatus {
					record("worker %d: %s status = %d, want %d; body: %s", i, step, resp.StatusCode, wantStatus, body)
					return false
				}
				return true
			}

			// 1. Upload a file only this worker uses.
			resp, body := env.upload(uniqueName, uniqueContent, nil)
			check("unique upload", resp, body, http.StatusCreated)

			// 2. Upload a file every worker uses; the server must hand out
			//    distinct names without losing anyone's data.
			resp, body = env.upload("same.txt", sharedContent, nil)
			if check("shared upload", resp, body, http.StatusCreated) {
				var up uploadResponse
				if err := json.Unmarshal(body, &up); err != nil {
					record("worker %d: decode shared upload: %v", i, err)
				} else {
					mu.Lock()
					if previous, dup := sameNames[up.File.Name]; dup {
						record("workers %q and %q received the same final name %q", previous, sharedContent, up.File.Name)
					}
					sameNames[up.File.Name] = sharedContent
					mu.Unlock()
				}
			}

			// 3. List while others are uploading.
			resp, body = env.request(http.MethodGet, "/api/files", nil, env.auth())
			if check("list", resp, body, http.StatusOK) {
				var list listResponse
				if err := json.Unmarshal(body, &list); err != nil {
					record("worker %d: decode listing: %v", i, err)
				}
			}

			// 4. Download our own file.
			resp, body = env.request(http.MethodGet, "/api/files/"+url.PathEscape(uniqueName), nil, env.auth())
			if check("download", resp, body, http.StatusOK) && string(body) != uniqueContent {
				record("worker %d: downloaded %q, want %q", i, body, uniqueContent)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(problems) > 0 {
		t.Fatalf("concurrent requests had %d problem(s):\n%s", len(problems), strings.Join(problems, "\n"))
	}

	// Exactly 2 files per worker, all with distinct names and intact content.
	list := listFiles(t, env, env.auth())
	if len(list.Files) != 2*workers {
		t.Fatalf("listing has %d files, want %d", len(list.Files), 2*workers)
	}
	if len(sameNames) != workers {
		t.Fatalf("got %d distinct final names for same.txt, want %d: %v", len(sameNames), workers, sameNames)
	}
	seenContent := make(map[string]bool, workers)
	for name, content := range sameNames {
		onDisk, err := os.ReadFile(filepath.Join(env.store.Root(), name))
		if err != nil {
			t.Errorf("shared upload %q missing on disk: %v", name, err)
			continue
		}
		if string(onDisk) != content {
			t.Errorf("shared upload %q holds %q, want %q", name, onDisk, content)
		}
		seenContent[content] = true
	}
	if len(seenContent) != workers {
		t.Errorf("shared uploads contain %d distinct payloads, want %d", len(seenContent), workers)
	}
	for _, name := range dirNames(t, env.store.Root()) {
		if strings.HasPrefix(name, ".") {
			t.Errorf("temporary file %q left behind after concurrent uploads", name)
		}
	}
}

/* ---------- Routing, validation, recovery ---------- */

func TestMethodAndRouteHandling(t *testing.T) {
	env := newTestEnv(t)
	if _, err := env.store.Save(strings.NewReader("keep me"), "keep.txt", testMaxUpload); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		method     string
		target     string
		headers    map[string]string
		wantStatus int
		wantAllow  string // checked against the Allow header when non-empty
	}{
		{"POST on file listing", http.MethodPost, "/api/files", env.auth(), http.StatusMethodNotAllowed, "GET"},
		{"GET on upload", http.MethodGet, "/api/upload", env.auth(), http.StatusMethodNotAllowed, "POST"},
		{"PUT on upload", http.MethodPut, "/api/upload", env.auth(), http.StatusMethodNotAllowed, "POST"},
		{"DELETE on download", http.MethodDelete, "/api/files/keep.txt", env.auth(), http.StatusMethodNotAllowed, "GET"},
		{"PUT on session", http.MethodPut, "/api/session", nil, http.StatusMethodNotAllowed, "GET"},
		{"GET on logout", http.MethodGet, "/api/logout", env.auth(), http.StatusMethodNotAllowed, "POST"},
		{"POST on index", http.MethodPost, "/", nil, http.StatusMethodNotAllowed, "GET"},
		{"unknown api path", http.MethodGet, "/api/unknown", env.auth(), http.StatusNotFound, ""},
		{"unknown api subpath", http.MethodGet, "/api/files/a/b", env.auth(), http.StatusNotFound, ""},
		{"unknown page", http.MethodGet, "/admin", nil, http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, _ := env.request(tt.method, tt.target, nil, tt.headers)
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			if tt.wantAllow != "" && !strings.Contains(resp.Header.Get("Allow"), tt.wantAllow) {
				t.Errorf("Allow = %q, want it to mention %s", resp.Header.Get("Allow"), tt.wantAllow)
			}
		})
	}

	// None of those requests modified the folder.
	if got := dirNames(t, env.store.Root()); len(got) != 1 || got[0] != "keep.txt" {
		t.Fatalf("shared folder = %v, want [keep.txt]", got)
	}
}

func TestPanicRecoveryReturnsGenericError(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	s := &Server{logger: logger}
	handler := s.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("sensitive internal detail")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "sensitive internal detail") {
		t.Errorf("panic value leaked to the client: %s", rec.Body.String())
	}
	m := decodeObject(t, rec.Body.Bytes())
	if m["error"] != "internal_error" {
		t.Errorf("error code = %v, want internal_error", m["error"])
	}
	if !strings.Contains(logs.String(), "panic") {
		t.Errorf("panic was not logged: %s", logs.String())
	}
}

func TestNewValidatesConfig(t *testing.T) {
	store, err := storage.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	token, err := auth.Generate()
	if err != nil {
		t.Fatal(err)
	}
	goodAssets := web.FS()

	tests := []struct {
		name string
		cfg  Config
	}{
		{"missing store", Config{Auth: token, Assets: goodAssets, MaxUploadBytes: 1}},
		{"missing token", Config{Store: store, Assets: goodAssets, MaxUploadBytes: 1}},
		{"missing assets", Config{Store: store, Auth: token, MaxUploadBytes: 1}},
		{"zero max upload", Config{Store: store, Auth: token, Assets: goodAssets, MaxUploadBytes: 0}},
		{"negative max upload", Config{Store: store, Auth: token, Assets: goodAssets, MaxUploadBytes: -5}},
		{"incomplete assets", Config{Store: store, Auth: token, Assets: fstest.MapFS{"index.html": {Data: []byte("x")}}, MaxUploadBytes: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if srv, err := New(tt.cfg); err == nil || srv != nil {
				t.Fatalf("New() = %v, %v; want nil, error", srv, err)
			}
		})
	}

	// A complete config works, even without an explicit logger.
	srv, err := New(Config{Store: store, Auth: token, Assets: goodAssets, MaxUploadBytes: 1})
	if err != nil || srv == nil {
		t.Fatalf("New(valid) = %v, %v; want a server", srv, err)
	}
}

func TestIsJSONContentType(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"application/json":                  true,
		"application/json; charset=utf-8":   true,
		"Application/JSON;charset=utf-8":    true,
		" application/json ":                true,
		"":                                  false,
		"text/plain":                        false,
		"application/x-www-form-urlencoded": false,
		"application/jsonp":                 false,
		"application/json-seq":              false,
	}
	for header, want := range tests {
		if got := isJSONContentType(header); got != want {
			t.Errorf("isJSONContentType(%q) = %v, want %v", header, got, want)
		}
	}
}

func TestContentDisposition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
	}{
		{"hello world.txt", `attachment; filename="hello world.txt"`},
		{"plain.txt", `attachment; filename=plain.txt`},
		{"résumé 2026.pdf", "attachment; filename*=utf-8''r%C3%A9sum%C3%A9%202026.pdf"},
		{`weird"name.txt`, `attachment; filename="weird\"name.txt"`},
	}
	for _, tt := range tests {
		got := contentDisposition(tt.name)
		if got != tt.want {
			t.Errorf("contentDisposition(%q) = %q, want %q", tt.name, got, tt.want)
		}
		mediaType, params, err := mime.ParseMediaType(got)
		if err != nil {
			t.Errorf("contentDisposition(%q) = %q is not parseable: %v", tt.name, got, err)
			continue
		}
		if mediaType != "attachment" || params["filename"] != tt.name {
			t.Errorf("contentDisposition(%q) parses to %q %v", tt.name, mediaType, params)
		}
	}
}

/* ---------- Logging ---------- */

func TestLogsNeverContainTheAccessToken(t *testing.T) {
	baseDir := t.TempDir()
	store, err := storage.New(filepath.Join(baseDir, "shared"))
	if err != nil {
		t.Fatal(err)
	}
	token, err := auth.Generate()
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	handler, err := New(Config{
		Store:          store,
		Auth:           token,
		Assets:         web.FS(),
		MaxUploadBytes: testMaxUpload,
		Logger:         logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	secret := token.String()
	send := func(method, target, body string, headers map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}

	// Exercise every path that touches the token: QR link, login (good and
	// bad), authenticated API calls, failed auth and logout.
	qrResp := send(http.MethodGet, "/?token="+url.QueryEscape(secret), "", nil)
	sessionID := sessionCookieFrom(t, qrResp).Value
	send(http.MethodGet, "/?token=wrong-guess", "", nil)
	send(http.MethodGet, "/api/session", "", nil)
	send(http.MethodPost, "/api/session", `{"token":"`+secret+`"}`, map[string]string{"Content-Type": "application/json"})
	send(http.MethodPost, "/api/session", `{"token":"wrong-guess"}`, map[string]string{"Content-Type": "application/json"})
	send(http.MethodPost, "/api/upload?name=notes.txt", "logged upload", map[string]string{
		"Authorization": "Bearer " + secret, "Content-Type": "application/octet-stream",
	})
	send(http.MethodGet, "/api/files", "", map[string]string{"Authorization": "Bearer " + secret})
	send(http.MethodGet, "/api/files/notes.txt", "", map[string]string{"Authorization": "Bearer " + secret})
	send(http.MethodGet, "/api/files", "", map[string]string{"Authorization": "Bearer wrong-guess"})
	send(http.MethodPost, "/api/logout", "{}", map[string]string{"Authorization": "Bearer " + secret, "Content-Type": "application/json"})

	logged := logs.String()
	if logged == "" {
		t.Fatal("expected some log output, got none")
	}
	for _, forbidden := range []string{secret, sessionID, "token=", "wrong-guess", "Authorization"} {
		if strings.Contains(logged, forbidden) {
			t.Errorf("logs contain forbidden sensitive substring %q:\n%s", forbidden, logged)
		}
	}
	// Useful, token-free events are still logged.
	for _, wanted := range []string{"file received", "session unlocked", "unlock attempt rejected", "session locked", "file=notes.txt"} {
		if !strings.Contains(logged, wanted) {
			t.Errorf("logs do not contain expected event %q:\n%s", wanted, logged)
		}
	}
	_ = baseDir
}
