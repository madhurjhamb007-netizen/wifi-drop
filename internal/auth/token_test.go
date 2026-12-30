package auth

import (
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestGenerateProducesUsableToken(t *testing.T) {
	t.Parallel()

	token, err := Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	value := token.String()

	if len(value) != base64.RawURLEncoding.EncodedLen(TokenBytes) {
		t.Fatalf("len(token) = %d, want %d", len(value), base64.RawURLEncoding.EncodedLen(TokenBytes))
	}
	if strings.ContainsAny(value, "+/=") {
		t.Fatalf("token %q contains characters that are not URL safe", value)
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("token is not valid unpadded base64url: %v", err)
	}
	if len(raw) != TokenBytes {
		t.Fatalf("decoded token length = %d, want %d", len(raw), TokenBytes)
	}
	if !token.Valid(value) {
		t.Fatal("token does not validate its own value")
	}
}

func TestTokensAreUnique(t *testing.T) {
	t.Parallel()

	const n = 500
	seen := make(map[string]struct{}, n)
	for range n {
		token, err := Generate()
		if err != nil {
			t.Fatalf("Generate() error = %v", err)
		}
		if _, dup := seen[token.String()]; dup {
			t.Fatalf("Generate() returned a duplicate token after %d tokens", len(seen))
		}
		seen[token.String()] = struct{}{}
	}
}

func TestValidRejectsWrongTokens(t *testing.T) {
	t.Parallel()

	token, err := Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	other, err := Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	good := token.String()

	flipped := []byte(good)
	if flipped[0] == 'A' {
		flipped[0] = 'B'
	} else {
		flipped[0] = 'A'
	}
	truncated := []byte(good)
	truncated[len(truncated)-1] = 'x'
	if string(truncated) == good {
		truncated[len(truncated)-1] = 'y'
	}

	tests := []struct {
		name      string
		candidate string
	}{
		{"empty", ""},
		{"other token", other.String()},
		{"prefix", good[:len(good)-1]},
		{"extra suffix", good + "x"},
		{"first character changed", string(flipped)},
		{"last character changed", string(truncated)},
		{"leading whitespace", " " + good},
		{"trailing whitespace", good + " "},
		{"uppercased", strings.ToUpper(good)},
		{"token with newline", good + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if token.Valid(tt.candidate) {
				t.Fatalf("Valid(%q) = true, want false", tt.candidate)
			}
		})
	}
}

func TestNilTokenIsNeverValid(t *testing.T) {
	t.Parallel()

	var token *Token
	if token.Valid("") || token.Valid("anything") {
		t.Fatal("nil token accepted a candidate")
	}
	if got := token.String(); got != "" {
		t.Fatalf("nil token String() = %q, want empty", got)
	}
	empty := &Token{}
	if empty.Valid("") || empty.Valid("anything") {
		t.Fatal("zero-value token accepted a candidate")
	}
}

func TestGeneratePropagatesRandomSourceFailure(t *testing.T) {
	t.Parallel()

	_, err := generate(failingReader{})
	if err == nil {
		t.Fatal("generate() error = nil, want failure from random source")
	}
}

func TestNewRejectsEmptyValue(t *testing.T) {
	t.Parallel()

	if _, err := New(""); !errors.Is(err, ErrMissingToken) {
		t.Fatalf("New(\"\") error = %v, want ErrMissingToken", err)
	}
	token, err := New("fixed-token")
	if err != nil {
		t.Fatalf("New(\"fixed-token\") error = %v", err)
	}
	if !token.Valid("fixed-token") || token.Valid("other") {
		t.Fatal("New() token validated the wrong values")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
