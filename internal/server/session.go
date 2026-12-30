package server

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"sync"
	"time"
)

const (
	sessionIDBytes  = 32
	sessionLifetime = 24 * time.Hour
	maxSessions     = 256
)

// sessionStore keeps the short-lived browser sessions created when a user
// scans the QR code, enters the token, or calls POST /api/session. Cookies hold
// an opaque random session ID rather than the access token, so locking the
// interface (POST /api/logout) really revokes that browser's access.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]session
	now      func() time.Time
}

type session struct {
	created time.Time
	expires time.Time
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: make(map[string]session), now: time.Now}
}

// create mints a new random session ID. Oldest sessions are evicted when the
// store is full, which bounds memory without letting an unauthenticated
// caller create entries.
func (st *sessionStore) create() (string, error) {
	buf := make([]byte, sessionIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("server: generate session id: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(buf)

	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	st.pruneLocked(now)
	for len(st.sessions) >= maxSessions {
		oldestID := ""
		var oldest time.Time
		for candidate, info := range st.sessions {
			if oldestID == "" || info.created.Before(oldest) {
				oldestID, oldest = candidate, info.created
			}
		}
		delete(st.sessions, oldestID)
	}
	st.sessions[id] = session{created: now, expires: now.Add(sessionLifetime)}
	return id, nil
}

// valid reports whether id refers to a live session.
func (st *sessionStore) valid(id string) bool {
	if id == "" {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	info, ok := st.sessions[id]
	if !ok {
		return false
	}
	if st.now().After(info.expires) {
		delete(st.sessions, id)
		return false
	}
	return true
}

// revoke deletes a session, if it exists.
func (st *sessionStore) revoke(id string) {
	if id == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.sessions, id)
}

func (st *sessionStore) pruneLocked(now time.Time) {
	for id, info := range st.sessions {
		if now.After(info.expires) {
			delete(st.sessions, id)
		}
	}
}
