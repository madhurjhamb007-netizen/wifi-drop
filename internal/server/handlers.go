package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wifi-drop/internal/size"
	"wifi-drop/internal/storage"
)

/* ---------- JSON helpers ---------- */

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		s.logger.Debug("write JSON response failed", "error", err)
	}
}

func (s *Server) writeError(w http.ResponseWriter, status int, code, message string) {
	s.writeJSON(w, status, errorBody{Error: code, Message: message})
}

func (s *Server) writeInvalidName(w http.ResponseWriter, err error) {
	var invalid *storage.InvalidNameError
	if errors.As(err, &invalid) {
		s.writeError(w, http.StatusBadRequest, "invalid_name", "Invalid file name: "+invalid.Reason+".")
		return
	}
	s.writeError(w, http.StatusBadRequest, "invalid_name", "Invalid file name.")
}

/* ---------- Authentication ---------- */

// authenticated reports whether r carries valid credentials.
//
// An explicit "Authorization: Bearer <access token>" header is checked against
// the access token (useful for scripts and API clients). Browser requests are
// checked against the live server-side session named by the session cookie.
// An explicit Authorization header always wins, so a malformed header is not
// rescued by a cookie that happens to be valid.
func (s *Server) authenticated(r *http.Request) bool {
	if header := r.Header.Get("Authorization"); header != "" {
		scheme, value, ok := strings.Cut(header, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return false
		}
		return s.token.Valid(strings.TrimSpace(value))
	}
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil {
		return false
	}
	return s.sessions.valid(cookie.Value)
}

// requireAuth rejects unauthenticated requests before they reach a handler.
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authenticated(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="wifi-drop"`)
			s.writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required. Scan the QR code or enter the access token.")
			return
		}
		next(w, r)
	}
}

// startSession mints a new server-side session and sends its opaque ID in an
// HttpOnly, SameSite=Strict cookie. Secure is intentionally off: the server
// speaks plain HTTP on a local network.
func (s *Server) startSession(w http.ResponseWriter) error {
	id, err := s.sessions.create()
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	return nil
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

/* ---------- Session endpoints ---------- */

type sessionStatusResponse struct {
	Authenticated bool `json:"authenticated"`
}

// handleSessionStatus lets the browser ask whether it already holds a valid
// session. It reveals nothing beyond the state of the caller's own cookie.
func (s *Server) handleSessionStatus(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, sessionStatusResponse{Authenticated: s.authenticated(r)})
}

type sessionRequest struct {
	Token string `json:"token"`
}

// handleSessionCreate exchanges a valid access token for a session cookie.
func (s *Server) handleSessionCreate(w http.ResponseWriter, r *http.Request) {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		s.writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Send the token as JSON with Content-Type: application/json.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req sessionRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
			return
		}
		s.writeError(w, http.StatusBadRequest, "invalid_json", `Send a JSON body such as {"token":"..."}.`)
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "invalid_json", "The request body must contain a single JSON object.")
		return
	}

	if !s.token.Valid(req.Token) {
		s.logger.Warn("unlock attempt rejected", "remote", remoteIP(r), "reason", "invalid token")
		s.writeError(w, http.StatusUnauthorized, "invalid_token",
			"That access token is not valid. Check the token printed in the Wi-Fi Drop terminal.")
		return
	}

	if err := s.startSession(w); err != nil {
		s.logger.Error("creating session failed", "error", err)
		s.writeError(w, http.StatusInternalServerError, "internal_error", "The session could not be created. Please try again.")
		return
	}
	s.logger.Info("session unlocked", "remote", remoteIP(r))
	w.WriteHeader(http.StatusNoContent)
}

// handleLogout revokes the caller's browser session and clears its cookie.
// The access token itself stays valid until the server restarts; only a
// restart rotates it. Requiring a JSON content type matches the other
// state-changing endpoint and keeps cross-site HTML forms from triggering it.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		s.writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Send Content-Type: application/json to lock the session.")
		return
	}
	if cookie, err := r.Cookie(SessionCookieName); err == nil {
		s.sessions.revoke(cookie.Value)
	}
	s.clearSessionCookie(w)
	s.logger.Info("session locked", "remote", remoteIP(r))
	w.WriteHeader(http.StatusNoContent)
}

/* ---------- File endpoints ---------- */

type listResponse struct {
	Files          []storage.File `json:"files"`
	MaxUploadBytes int64          `json:"maxUploadBytes"`
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.store.List()
	if err != nil {
		s.logger.Error("listing shared folder failed", "error", err)
		s.writeError(w, http.StatusInternalServerError, "internal_error", "The shared folder could not be read.")
		return
	}
	if files == nil {
		files = []storage.File{}
	}
	s.writeJSON(w, http.StatusOK, listResponse{Files: files, MaxUploadBytes: s.maxUploadBytes})
}

type uploadResponse struct {
	File         storage.File `json:"file"`
	Renamed      bool         `json:"renamed"`
	OriginalName string       `json:"originalName"`
}

// handleUpload streams a raw request body into the shared folder under the
// name given in the "name" query parameter. Nothing is buffered in memory
// beyond a small copy buffer, and nothing is kept if the upload is rejected.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		s.writeError(w, http.StatusBadRequest, "missing_name", `Provide a file name in the "name" query parameter.`)
		return
	}
	if err := storage.ValidateName(name); err != nil {
		s.writeInvalidName(w, err)
		return
	}

	tooLarge := func() {
		s.writeError(w, http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("The file is too large. The maximum upload size is %s.", size.Format(s.maxUploadBytes)))
	}

	// A declared length above the limit is rejected before reading any body.
	if r.ContentLength > s.maxUploadBytes {
		w.Header().Set("Connection", "close")
		tooLarge()
		return
	}

	// Uploads may legitimately take longer than the server-wide timeouts, so
	// this request gets its own transfer deadline.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(s.transferTimeout))
	_ = rc.SetWriteDeadline(time.Now().Add(s.transferTimeout))

	// MaxBytesReader is a second line of defence on top of the limit enforced
	// inside storage.Save; it also tells net/http to close the connection.
	body := http.MaxBytesReader(w, r.Body, s.maxUploadBytes)
	file, err := s.store.Save(body, name, s.maxUploadBytes)
	if err != nil {
		var (
			invalid  *storage.InvalidNameError
			maxBytes *http.MaxBytesError
		)
		switch {
		case errors.As(err, &invalid):
			s.writeInvalidName(w, err)
		case errors.Is(err, storage.ErrTooLarge) || errors.As(err, &maxBytes):
			tooLarge()
		case errors.Is(err, context.Canceled) || r.Context().Err() != nil:
			// The client went away; there is nobody left to answer.
			s.logger.Info("upload interrupted by client", "remote", remoteIP(r))
		default:
			s.logger.Error("saving upload failed", "error", err, "remote", remoteIP(r))
			s.writeError(w, http.StatusInternalServerError, "internal_error", "The file could not be saved. Please try again.")
		}
		return
	}

	renamed := file.Name != name
	w.Header().Set("Location", "/api/files/"+url.PathEscape(file.Name))
	s.logger.Info("file received", "file", file.Name, "bytes", file.Size, "renamed", renamed, "remote", remoteIP(r))
	s.writeJSON(w, http.StatusCreated, uploadResponse{File: file, Renamed: renamed, OriginalName: name})
}

// handleDownload streams a file from the shared folder. It supports HEAD,
// range requests and conditional requests through http.ServeContent.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	file, meta, err := s.store.Open(name)
	if err != nil {
		var invalid *storage.InvalidNameError
		switch {
		case errors.As(err, &invalid):
			s.writeError(w, http.StatusBadRequest, "invalid_name", "Invalid file name.")
		case errors.Is(err, storage.ErrNotFound):
			s.writeError(w, http.StatusNotFound, "not_found", "That file is no longer in the shared folder.")
		default:
			s.logger.Error("opening shared file failed", "error", err)
			s.writeError(w, http.StatusInternalServerError, "internal_error", "The file could not be opened.")
		}
		return
	}
	defer file.Close()

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(s.transferTimeout))
	_ = rc.SetWriteDeadline(time.Now().Add(s.transferTimeout))

	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", contentDisposition(meta.Name))
	h.Set("X-Content-Type-Options", "nosniff")

	// ServeContent sets Content-Length, Accept-Ranges and Last-Modified, and
	// handles Range, If-Modified-Since, HEAD and client disconnects.
	http.ServeContent(w, r, meta.Name, meta.Modified, file)
}

// contentDisposition builds an attachment header that is safe for any valid
// UTF-8 file name; mime.FormatMediaType uses RFC 2231 encoding when needed.
func contentDisposition(name string) string {
	if value := mime.FormatMediaType("attachment", map[string]string{"filename": name}); value != "" {
		return value
	}
	return "attachment"
}
