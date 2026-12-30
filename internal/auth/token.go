// Package auth provides the access token that protects a Wi-Fi Drop session.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
)

// TokenBytes is the amount of entropy in a session token. 32 bytes (256 bits)
// makes guessing a token over a local network infeasible.
const TokenBytes = 32

// Token is a cryptographically random access token. The zero value is not
// valid and must not be used.
type Token struct {
	value string
}

// Generate creates a new random access token using crypto/rand.
func Generate() (*Token, error) {
	return generate(rand.Reader)
}

// generate is split out from Generate so tests can exercise the failure path.
func generate(random io.Reader) (*Token, error) {
	buf := make([]byte, TokenBytes)
	if _, err := io.ReadFull(random, buf); err != nil {
		return nil, fmt.Errorf("auth: generate token: %w", err)
	}
	return &Token{value: base64.RawURLEncoding.EncodeToString(buf)}, nil
}

// String returns the token in its URL-safe textual form. It is intentionally
// only used where the token must be revealed to the user (the startup banner,
// the QR URL and API bearer credentials); callers must never log it.
func (t *Token) String() string {
	if t == nil {
		return ""
	}
	return t.value
}

// Valid reports whether candidate matches the token. The comparison is done
// over fixed-length digests in constant time, so it leaks neither the token's
// contents nor partial matches.
func (t *Token) Valid(candidate string) bool {
	if t == nil || t.value == "" || candidate == "" {
		return false
	}
	want := sha256.Sum256([]byte(t.value))
	got := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}

// ErrMissingToken is returned when a token is constructed from an empty value.
var ErrMissingToken = errors.New("auth: token must not be empty")

// New wraps an existing token string, for example one supplied by a caller
// that persists tokens itself.
func New(value string) (*Token, error) {
	if value == "" {
		return nil, ErrMissingToken
	}
	return &Token{value: value}, nil
}
